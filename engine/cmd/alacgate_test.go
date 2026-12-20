package main

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func writeAsync(w *gatedWriter, n int) <-chan error {
	ch := make(chan error, 1)
	go func() { _, err := w.Write(make([]byte, n)); ch <- err }()
	return ch
}

func expectBlocked(t *testing.T, ch <-chan error, what string) {
	t.Helper()
	select {
	case err := <-ch:
		t.Fatalf("%s: write returned (%v), want it parked", what, err)
	case <-time.After(50 * time.Millisecond):
	}
}

func expectDone(t *testing.T, ch <-chan error, what string) {
	t.Helper()
	select {
	case err := <-ch:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(time.Second):
		t.Fatalf("%s: write still parked", what)
	}
}

func TestALACGate_BackgroundParksUntilForegroundHasStartBytes(t *testing.T) {
	g := newALACGate()
	var bgBuf, fgBuf bytes.Buffer
	bg := g.writer(context.Background(), audioCacheKey{"bg", "alac"}, &bgBuf).(*gatedWriter)
	fg := g.writer(context.Background(), audioCacheKey{"fg", "alac"}, &fgBuf).(*gatedWriter)

	g.Foreground(audioCacheKey{"fg", "alac"}, true)
	parked := writeAsync(bg, 10)
	expectBlocked(t, parked, "background")

	// The foreground itself is never parked, and partial progress does not release.
	expectDone(t, writeAsync(fg, alacStartBytes-1), "foreground")
	expectBlocked(t, parked, "background after partial foreground")

	expectDone(t, writeAsync(fg, 1), "foreground")
	expectDone(t, parked, "background after release")
	if bgBuf.Len() != 10 {
		t.Fatalf("background wrote %d bytes, want 10", bgBuf.Len())
	}
}

func TestALACGate_DoneReleases(t *testing.T) {
	g := newALACGate()
	bg := g.writer(context.Background(), audioCacheKey{"bg", "alac"}, &bytes.Buffer{}).(*gatedWriter)
	g.Foreground(audioCacheKey{"fg", "alac"}, true)
	parked := writeAsync(bg, 1)
	expectBlocked(t, parked, "background")

	g.done(audioCacheKey{"someone-else", "alac"}) // only the foreground's end releases
	expectBlocked(t, parked, "background after unrelated done")

	g.done(audioCacheKey{"fg", "alac"})
	expectDone(t, parked, "background after foreground done")
}

func TestALACGate_NoHoldNeverParks(t *testing.T) {
	g := newALACGate()
	bg := g.writer(context.Background(), audioCacheKey{"bg", "alac"}, &bytes.Buffer{}).(*gatedWriter)
	g.Foreground(audioCacheKey{"fg", "alac"}, false) // already cached or well advanced
	expectDone(t, writeAsync(bg, 1), "background with no hold")
}

func TestALACGatePrioritizesExistingWriterForForegroundAsset(t *testing.T) {
	g := newALACGate()
	ctx := context.Background()
	asset := "track"
	previousSession := g.writer(ctx, audioCacheKey{asset, "alac"}, &bytes.Buffer{}).(*gatedWriter)
	differentCodec := g.writer(ctx, audioCacheKey{asset, "aac"}, &bytes.Buffer{}).(*gatedWriter)
	foregroundKey := audioCacheKey{asset, "alac"}
	g.Foreground(foregroundKey, true)
	defer g.done(foregroundKey)

	parked := writeAsync(differentCodec, 1)
	expectBlocked(t, parked, "different codec")
	expectDone(t, writeAsync(previousSession, alacStartBytes), "writer from previous playback session")
	expectDone(t, parked, "different codec after release")
}

func TestALACGate_NewForegroundSupersedes(t *testing.T) {
	g := newALACGate()
	first := audioCacheKey{"a", "alac"}
	next := audioCacheKey{"b", "alac"}
	a := g.writer(context.Background(), first, &bytes.Buffer{}).(*gatedWriter)
	b := g.writer(context.Background(), next, &bytes.Buffer{}).(*gatedWriter)
	g.Foreground(first, true)
	prewarm := writeAsync(b, 1)
	expectBlocked(t, prewarm, "prewarm")

	g.Foreground(next, true)
	expectDone(t, prewarm, "new foreground")
	former := writeAsync(a, 1)
	expectBlocked(t, former, "former foreground")
	g.done(next)
	expectDone(t, former, "former foreground after release")
}

func TestALACGate_ContextCancelUnparks(t *testing.T) {
	g := newALACGate()
	ctx, cancel := context.WithCancel(context.Background())
	bg := g.writer(ctx, audioCacheKey{"bg", "alac"}, &bytes.Buffer{}).(*gatedWriter)
	g.Foreground(audioCacheKey{"fg", "alac"}, true)
	parked := writeAsync(bg, 1)
	expectBlocked(t, parked, "background")
	cancel()
	select {
	case err := <-parked:
		if err == nil {
			t.Fatal("cancelled write returned nil error")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled write still parked")
	}
}

func TestALACGate_NilIsTransparent(t *testing.T) {
	var g *alacGate
	var buf bytes.Buffer
	g.Foreground(audioCacheKey{"x", "alac"}, true)
	g.done(audioCacheKey{"x", "alac"})
	w := g.writer(context.Background(), audioCacheKey{"x", "alac"}, &buf)
	if _, err := w.Write([]byte("ok")); err != nil || buf.String() != "ok" {
		t.Fatalf("nil gate altered the write: %q, %v", buf.String(), err)
	}
}

func TestALACGateWriterRefcountDoesNotReleaseEarly(t *testing.T) {
	g := newALACGate()
	fg := audioCacheKey{"track", "alac-192000-24"}
	bg := g.writer(context.Background(), audioCacheKey{"other", "alac-96000-24"}, &bytes.Buffer{}).(*gatedWriter)

	g.enterWriter(fg)
	g.enterWriter(fg)
	g.Foreground(fg, true)

	parked := writeAsync(bg, 1)
	expectBlocked(t, parked, "background while two foreground writers are active")

	g.leaveWriter(fg)
	expectBlocked(t, parked, "background after only first foreground writer finishes")

	g.leaveWriter(fg)
	expectDone(t, parked, "background after last foreground writer finishes")
}
