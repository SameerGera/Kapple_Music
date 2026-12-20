package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"engine/core/diskcache"
	"engine/core/media"
	"engine/core/pipeline"
	"engine/core/playback"
	"engine/core/prefetch"
	"engine/core/vlc"
	"engine/internal/ring"
)

type cacheTestProvider struct {
	codec   pipeline.Codec
	sr, bd  int
	streams atomic.Int32
}

func (p *cacheTestProvider) Open(context.Context, media.OpenRequest) (*media.Session, error) {
	return &media.Session{
		Kind: "song",
		Tracks: []media.Track{{
			Kind:       pipeline.KindAudio,
			Codec:      p.codec,
			SampleRate: p.sr,
			BitDepth:   p.bd,
			Open: func(context.Context) (*pipeline.Stream, error) {
				return &pipeline.Stream{
					Kind: pipeline.KindAudio,
					Source: mvAudioTestSource(func(w io.Writer) error {
						p.streams.Add(1)
						_, err := io.WriteString(w, "audio-bytes")
						return err
					}),
				}, nil
			},
		}},
	}, nil
}

func TestAudioCacheQualifierIsolatesALACTiers(t *testing.T) {
	cases := []struct {
		sess *playback.Session
		want string
	}{
		{&playback.Session{Codec: "alac", SampleRate: 44100, BitDepth: 16}, "alac-44100-16"},
		{&playback.Session{Codec: "alac", SampleRate: 48000, BitDepth: 24}, "alac-48000-24"},
		{&playback.Session{Codec: "alac", SampleRate: 96000, BitDepth: 24}, "alac-96000-24"},
		{&playback.Session{Codec: "alac", SampleRate: 192000, BitDepth: 24}, "alac-192000-24"},
		{&playback.Session{Codec: "alac"}, "alac"},
		{&playback.Session{Codec: "atmos"}, "atmos"},
		{&playback.Session{Codec: "aac"}, "aac"},
	}
	for _, tc := range cases {
		if got := audioCacheQualifier(tc.sess); got != tc.want {
			t.Errorf("audioCacheQualifier(%+v) = %q, want %q", tc.sess, got, tc.want)
		}
	}
}

func TestHandleCreatePlaybackPrecacheAndCancel(t *testing.T) {
	dc, err := diskcache.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &cacheTestProvider{codec: pipeline.CodecALAC, sr: 192000, bd: 24}
	pm := playback.NewWithProvider(prov)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &APIServer{
		pm:          pm,
		scheduler:   prefetch.NewScheduler(pm, func() string { return "tok" }, func() string { return "mut" }, nil, 1),
		diskCache:   dc,
		alac:        newALACGate(),
		events:      newEventBus(newEpochManager()),
		openCB:      newCircuitBreaker(3, time.Minute),
		openLatency: ring.New(16),
		shutdownCtx: ctx,
	}
	defer s.scheduler.Stop()

	// precache:false must NOT kick off a full-track streaming download.
	reqNoPrecache := httptest.NewRequest(http.MethodPost, "/api/v1/playback", strings.NewReader(
		`{"assetId":"111","storefront":"us","token":"t","mediaUserToken":"m","precache":false,"capabilities":{"lossless":true,"hiRes":true}}`,
	))
	rec := httptest.NewRecorder()
	s.handleCreatePlayback(rec, reqNoPrecache)
	if rec.Code != http.StatusCreated {
		t.Fatalf("precache:false status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	time.Sleep(40 * time.Millisecond)
	if prov.streams.Load() != 0 {
		t.Fatalf("precache:false started %d stream download(s), want 0", prov.streams.Load())
	}

	// Default precache (nil) writes under the quality-tiered qualifier.
	reqDefault := httptest.NewRequest(http.MethodPost, "/api/v1/playback", strings.NewReader(
		`{"assetId":"222","storefront":"us","token":"t","mediaUserToken":"m","capabilities":{"lossless":true,"hiRes":true}}`,
	))
	rec2 := httptest.NewRecorder()
	s.handleCreatePlayback(rec2, reqDefault)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("default status = %d, want 201 (%s)", rec2.Code, rec2.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := dc.Path("222", "alac-192000-24"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := dc.Path("222", "alac-192000-24"); !ok {
		t.Fatal("expected committed entry under alac-192000-24")
	}
	if _, ok := dc.Path("222", "alac-44100-16"); ok {
		t.Fatal("192 kHz entry collided with 44.1 kHz tier")
	}
}

func TestHandlePlaybackAudioReusesActiveAtmosStreamingWriter(t *testing.T) {
	dc, err := diskcache.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &cacheTestProvider{codec: pipeline.CodecAtmos}
	s := &APIServer{
		pm:        playback.NewWithProvider(prov),
		diskCache: dc,
	}
	sess, err := s.pm.Open(context.Background(), playback.OpenRequest{AssetID: "atmos1", Atmos: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.pm.Release(sess.ID)

	spw, err := dc.BeginStreamingPut("atmos1", "atmos")
	if err != nil || spw == nil {
		t.Fatalf("BeginStreamingPut: %v", err)
	}
	if _, err := io.WriteString(spw, "atmos-data"); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		spw.Commit() //nolint:errcheck
	}()

	r := httptest.NewRequest(http.MethodGet, "/audio", nil)
	r.SetPathValue("id", sess.ID)
	w := httptest.NewRecorder()
	s.handlePlaybackAudio(w, r)

	if w.Code != http.StatusOK || w.Body.String() != "atmos-data" {
		t.Fatalf("status=%d body=%q, want 200 atmos-data", w.Code, w.Body.String())
	}
	if got := prov.streams.Load(); got != 0 {
		t.Fatalf("expected active streaming writer reuse without double pm.Stream, got %d", got)
	}
}

func TestVLCPauseResumeSessionOwnership(t *testing.T) {
	s := &APIServer{
		vlcPlayer: &vlc.Player{},
	}
	gen, ctx := s.vlcGate.beginLoad(context.Background(), func() {})
	if attached, err := s.vlcGate.loadIfCurrent(ctx, gen, "sess-owner", func() error { return nil }); err != nil || !attached {
		t.Fatalf("loadIfCurrent: attached=%v err=%v", attached, err)
	}

	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		body string
		want int
	}{
		{"pause stale", s.handleVLCPause, `{"sessionId":"sess-old"}`, http.StatusConflict},
		{"resume stale", s.handleVLCResume, `{"sessionId":"sess-old"}`, http.StatusConflict},
		{"pause owner", s.handleVLCPause, `{"sessionId":"sess-owner"}`, http.StatusOK},
		{"resume owner", s.handleVLCResume, `{"sessionId":"sess-owner"}`, http.StatusOK},
		{"pause empty body legacy", s.handleVLCPause, ``, http.StatusOK},
		{"resume bad json", s.handleVLCResume, `{bad`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.h(rec, httptest.NewRequest(http.MethodPost, "/api/v1/vlc/cmd", strings.NewReader(tc.body)))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestHandleVLCLoadSupersededReturns409(t *testing.T) {
	dc, err := diskcache.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &cacheTestProvider{codec: pipeline.CodecALAC, sr: 96000, bd: 24}
	s := &APIServer{
		pm:        playback.NewWithProvider(prov),
		diskCache: dc,
		alac:      newALACGate(),
		vlcPlayer: &vlc.Player{},
	}
	sess, err := s.pm.Open(context.Background(), playback.OpenRequest{AssetID: "999", Lossless: true, HiRes: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.pm.Release(sess.ID)

	spw, err := dc.BeginStreamingPut("999", "alac-96000-24")
	if err != nil || spw == nil {
		t.Fatalf("BeginStreamingPut: %v", err)
	}
	defer spw.Discard()

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleVLCLoad(rec, httptest.NewRequest(
			http.MethodPost,
			"/api/v1/vlc/load",
			strings.NewReader(`{"sessionId":"`+sess.ID+`","assetId":"999","startMs":0}`),
		))
	}()

	time.Sleep(30 * time.Millisecond)
	s.vlcGate.beginLoad(context.Background(), func() {})

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("superseded handleVLCLoad did not return promptly")
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
}

func TestHandleCreatePlaybackCanceledSkipsCache(t *testing.T) {
	dc, err := diskcache.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &cacheTestProvider{codec: pipeline.CodecALAC, sr: 96000, bd: 24}
	pm := playback.NewWithProvider(prov)
	s := &APIServer{
		pm:          pm,
		scheduler:   prefetch.NewScheduler(pm, func() string { return "tok" }, func() string { return "mut" }, nil, 1),
		diskCache:   dc,
		alac:        newALACGate(),
		events:      newEventBus(newEpochManager()),
		openCB:      newCircuitBreaker(3, time.Minute),
		openLatency: ring.New(16),
		shutdownCtx: context.Background(),
	}
	defer s.scheduler.Stop()

	// Pre-warm a matching session so handleCreatePlayback succeeds even with a canceled ctx.
	pre, err := pm.Open(context.Background(), playback.OpenRequest{AssetID: "333", Storefront: "us", Lossless: true, HiRes: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/playback", strings.NewReader(
		`{"assetId":"333","storefront":"us","token":"t","mediaUserToken":"m","capabilities":{"lossless":true,"hiRes":true}}`,
	)).WithContext(ctx)
	rec := httptest.NewRecorder()
	s.handleCreatePlayback(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	time.Sleep(40 * time.Millisecond)
	if prov.streams.Load() != 0 {
		t.Fatalf("canceled request started %d stream download(s), want 0", prov.streams.Load())
	}
	pm.Release(pre.ID)
}
