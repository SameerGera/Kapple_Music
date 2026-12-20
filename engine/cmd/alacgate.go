package main

import (
	"context"
	"io"
	"sync"
	"time"
)

// Foreground-first scheduling for ALAC cache downloads.
//
// The CDN link is shared by every download, so when the user starts a track while an
// earlier track's (or the next track's gapless pre-warm) download is still running, all
// of them fetch at once and the track the player is waiting on gets a fraction of the
// bandwidth. alacGate parks every background download's writer from the moment the
// player loads a track until that track has its first alacStartBytes on disk (or it ends,
// or alacHoldMax passes), then lets them continue. Parking is back-pressure on the
// writer: the stream stops pulling from the CDN until released.
const (
	alacStartBytes = 3 << 20
	alacHoldMax    = 15 * time.Second
)

// Playback sessions for the same asset and codec share a cache writer.
type audioCacheKey struct {
	assetID string
	codec   string
}

type alacGate struct {
	mu      sync.Mutex
	fg      audioCacheKey         // cache writer the player is waiting on
	held    bool                  // background writers park while true
	wake    chan struct{}         // closed when held goes false; non-nil while held
	seen    int64                 // bytes the foreground session has written since Foreground
	gen     uint64                // invalidates the cap timer of a superseded Foreground call
	writers map[audioCacheKey]int // active download writers per cache key
}

func newALACGate() *alacGate { return &alacGate{} }

// Foreground marks key as the download the player is waiting on. With hold set, every
// other writer parks until key has written alacStartBytes, ends, or alacHoldMax
// elapses. A nil gate does nothing.
func (g *alacGate) Foreground(key audioCacheKey, hold bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fg, g.seen = key, 0
	g.gen++
	// Wake parked writers so one promoted to foreground can recheck its priority.
	g.setHeldLocked(false)
	g.setHeldLocked(hold)
	if hold {
		gen := g.gen
		time.AfterFunc(alacHoldMax, func() {
			g.mu.Lock()
			if g.gen == gen {
				g.setHeldLocked(false)
			}
			g.mu.Unlock()
		})
	}
}

func (g *alacGate) setHeldLocked(h bool) {
	if h == g.held {
		return
	}
	g.held = h
	if h {
		g.wake = make(chan struct{})
	} else {
		close(g.wake)
	}
}

// enterWriter records an active background download writer for key.
func (g *alacGate) enterWriter(key audioCacheKey) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.writers == nil {
		g.writers = make(map[audioCacheKey]int)
	}
	g.writers[key]++
	g.mu.Unlock()
}

// leaveWriter marks one writer for key finished and releases the hold only when
// no other writer for the foreground key remains active.
func (g *alacGate) leaveWriter(key audioCacheKey) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.writers[key] > 0 {
		g.writers[key]--
	}
	if key == g.fg && g.writers[key] == 0 {
		g.setHeldLocked(false)
	}
	g.mu.Unlock()
}

// done is called when a foreground load exits without attaching a streaming
// reader: a failed or aborted foreground must not keep the others parked.
func (g *alacGate) done(key audioCacheKey) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if key == g.fg {
		g.setHeldLocked(false)
	}
	g.mu.Unlock()
}

// wait blocks a non-foreground writer while the gate is held.
func (g *alacGate) wait(ctx context.Context, key audioCacheKey) error {
	for {
		g.mu.Lock()
		if !g.held || key == g.fg {
			g.mu.Unlock()
			return nil
		}
		wake := g.wake
		g.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (g *alacGate) wrote(key audioCacheKey, n int) {
	g.mu.Lock()
	if key == g.fg && g.held {
		g.seen += int64(n)
		if g.seen >= alacStartBytes {
			g.setHeldLocked(false)
		}
	}
	g.mu.Unlock()
}

// writer wraps w so writes for a cache entry take part in the gate.
func (g *alacGate) writer(ctx context.Context, key audioCacheKey, w io.Writer) io.Writer {
	if g == nil {
		return w
	}
	return &gatedWriter{g: g, ctx: ctx, key: key, w: w}
}

type gatedWriter struct {
	g   *alacGate
	ctx context.Context
	key audioCacheKey
	w   io.Writer
}

func (gw *gatedWriter) Write(p []byte) (int, error) {
	if err := gw.g.wait(gw.ctx, gw.key); err != nil {
		return 0, err
	}
	n, err := gw.w.Write(p)
	if n > 0 {
		gw.g.wrote(gw.key, n)
	}
	return n, err
}
