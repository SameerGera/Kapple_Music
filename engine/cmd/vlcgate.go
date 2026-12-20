package main

import (
	"context"
	"sync"
)

// vlcGate remembers which playback session currently owns the libvlc player so
// a delayed seek from a track the user already skipped cannot move the next one.
type vlcGate struct {
	mu            sync.Mutex // guards cur, generation, cancelPending (never held across libVLC calls)
	execMu        sync.Mutex // serializes libVLC media/transport calls (always acquired outside mu)
	cur           string
	generation    uint64
	cancelPending context.CancelFunc
}

func (g *vlcGate) beginLoad(ctx context.Context, foreground func()) (uint64, context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancelPendingLocked()
	g.generation++
	ctx, g.cancelPending = context.WithCancel(ctx)
	// Set download priority in generation order when loads arrive together.
	foreground()
	return g.generation, ctx
}

func (g *vlcGate) finishLoad(generation uint64, finish func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation == generation {
		g.cancelPendingLocked()
		finish()
	}
}

func (g *vlcGate) cancelPendingLocked() {
	if g.cancelPending != nil {
		g.cancelPending()
		g.cancelPending = nil
	}
}

// loadIfCurrent attaches the source only if no newer load or stop invalidated it.
func (g *vlcGate) loadIfCurrent(ctx context.Context, generation uint64, id string, load func() error) (bool, error) {
	g.execMu.Lock()
	defer g.execMu.Unlock()

	g.mu.Lock()
	if g.generation != generation {
		g.mu.Unlock()
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return false, err
	}
	// The previous track remains seekable during prebuffering. Once the player
	// attempts replacement its previous media may have been detached.
	g.cur = ""
	g.mu.Unlock()

	if err := load(); err != nil {
		return true, err
	}

	g.mu.Lock()
	if g.generation == generation {
		g.cur = id
		g.mu.Unlock()
		return true, nil
	}
	g.mu.Unlock()
	return false, nil
}

func (g *vlcGate) stop(stop func()) {
	g.mu.Lock()
	g.cancelPendingLocked()
	g.generation++
	g.cur = ""
	g.mu.Unlock()

	g.execMu.Lock()
	defer g.execMu.Unlock()
	stop()
}

// seekIfOwner serializes the ownership check and seek with player replacement.
func (g *vlcGate) seekIfOwner(id string, seek func()) bool {
	g.execMu.Lock()
	defer g.execMu.Unlock()

	g.mu.Lock()
	owns := id != "" && id == g.cur
	g.mu.Unlock()
	if !owns {
		return false
	}
	seek()
	return true
}

// commandIfOwner runs a transport command (pause/resume) serialized with load/stop.
// When id is non-empty it must match the active owner; empty id is permitted for
// legacy callers that do not pass a sessionId.
func (g *vlcGate) commandIfOwner(id string, cmd func()) bool {
	g.execMu.Lock()
	defer g.execMu.Unlock()

	if id != "" {
		g.mu.Lock()
		owns := id == g.cur
		g.mu.Unlock()
		if !owns {
			return false
		}
	}
	cmd()
	return true
}
