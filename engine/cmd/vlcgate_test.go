package main

import (
	"context"
	"sync"
	"testing"
)

func TestVLCGate(t *testing.T) {
	var g vlcGate
	if g.seekIfOwner("", func() {}) || g.seekIfOwner("a", func() {}) {
		t.Fatal("fresh gate must own nothing")
	}
	first, firstCtx := g.beginLoad(context.Background(), func() {})
	attached, err := g.loadIfCurrent(firstCtx, first, "a", func() error { return nil })
	if err != nil || !attached {
		t.Fatalf("current load: attached=%v err=%v", attached, err)
	}
	if !g.seekIfOwner("a", func() {}) || g.seekIfOwner("b", func() {}) || g.seekIfOwner("", func() {}) {
		t.Fatal("only the current session may drive the player")
	}
	second, secondCtx := g.beginLoad(context.Background(), func() {})
	attached, err = g.loadIfCurrent(secondCtx, second, "b", func() error { return nil })
	if err != nil || !attached {
		t.Fatalf("newer load: attached=%v err=%v", attached, err)
	}
	if g.seekIfOwner("a", func() {}) {
		t.Fatal("a superseded session must be rejected")
	}
	stopped := false
	g.stop(func() { stopped = true })
	if !stopped {
		t.Fatal("stop callback was not called")
	}
	if g.seekIfOwner("b", func() {}) {
		t.Fatal("cleared gate must own nothing")
	}
}

func TestVLCGateRejectsSupersededPendingLoad(t *testing.T) {
	var g vlcGate
	pending, pendingCtx := g.beginLoad(context.Background(), func() {})
	current, currentCtx := g.beginLoad(context.Background(), func() {})
	if pendingCtx.Err() != context.Canceled {
		t.Fatal("superseded load is still waiting for data")
	}
	g.finishLoad(pending, func() { t.Fatal("stale load released current foreground priority") })
	if currentCtx.Err() != nil {
		t.Fatal("finishing a superseded load canceled the current load")
	}

	called := false
	attached, err := g.loadIfCurrent(pendingCtx, pending, "old", func() error {
		called = true
		return nil
	})
	if err != nil || attached || called {
		t.Fatalf("stale load attached=%v called=%v err=%v", attached, called, err)
	}
	if g.seekIfOwner("old", func() {}) {
		t.Fatal("stale load must not take ownership")
	}

	g.stop(func() {})
	if currentCtx.Err() != context.Canceled {
		t.Fatal("stopped load is still waiting for data")
	}
	attached, err = g.loadIfCurrent(currentCtx, current, "stopped", func() error {
		called = true
		return nil
	})
	if err != nil || attached || called {
		t.Fatalf("load invalidated by stop attached=%v called=%v err=%v", attached, called, err)
	}
}

func TestVLCGateDoesNotDispatchStaleSeek(t *testing.T) {
	var g vlcGate
	first, firstCtx := g.beginLoad(context.Background(), func() {})
	if attached, err := g.loadIfCurrent(firstCtx, first, "previous", func() error { return nil }); err != nil || !attached {
		t.Fatalf("first load: attached=%v err=%v", attached, err)
	}
	canceledRequest, cancel := context.WithCancel(context.Background())
	pending, pendingCtx := g.beginLoad(canceledRequest, func() {})
	if !g.seekIfOwner("previous", func() {}) {
		t.Fatal("playing session lost ownership while replacement was prebuffering")
	}
	cancel()
	if attached, err := g.loadIfCurrent(pendingCtx, pending, "next", func() error {
		t.Fatal("canceled load reached the player")
		return nil
	}); err != context.Canceled || attached {
		t.Fatalf("canceled load: attached=%v err=%v", attached, err)
	}
	g.finishLoad(pending, func() {})
	if !g.seekIfOwner("previous", func() {}) {
		t.Fatal("playing session lost ownership after prebuffering was canceled")
	}
	second, secondCtx := g.beginLoad(context.Background(), func() {})
	if attached, err := g.loadIfCurrent(secondCtx, second, "next", func() error { return nil }); err != nil || !attached {
		t.Fatalf("replacement load: attached=%v err=%v", attached, err)
	}
	if g.seekIfOwner("previous", func() { t.Fatal("seek touched the replacement track") }) {
		t.Fatal("previous session regained ownership")
	}
	called := false
	if !g.seekIfOwner("next", func() { called = true }) || !called {
		t.Fatal("current session's seek was not dispatched")
	}
}

func TestVLCGateConcurrent(t *testing.T) {
	var g vlcGate
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); g.beginLoad(context.Background(), func() {}) }()
		go func() { defer wg.Done(); _ = g.seekIfOwner("x", func() {}) }()
	}
	wg.Wait()
}

func TestVLCGateBeginLoadNotBlockedByLoad(t *testing.T) {
	var g vlcGate
	first, firstCtx := g.beginLoad(context.Background(), func() {})
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		attached, _ := g.loadIfCurrent(firstCtx, first, "s1", func() error {
			close(entered)
			<-release
			return nil
		})
		done <- attached
	}()
	<-entered

	second, secondCtx := g.beginLoad(context.Background(), func() {})
	if firstCtx.Err() != context.Canceled {
		t.Fatal("beginLoad did not cancel superseded load while prior load executed")
	}
	if second == first || secondCtx.Err() != nil {
		t.Fatal("new load generation was not issued cleanly")
	}
	close(release)
	if attached := <-done; attached {
		t.Fatal("superseded load must not report attached after newer beginLoad")
	}
	if g.seekIfOwner("s1", func() {}) {
		t.Fatal("superseded load must not claim ownership")
	}
}

func TestVLCGateCommandIfOwner(t *testing.T) {
	var g vlcGate
	gen, ctx := g.beginLoad(context.Background(), func() {})
	if attached, err := g.loadIfCurrent(ctx, gen, "active", func() error { return nil }); err != nil || !attached {
		t.Fatalf("load: attached=%v err=%v", attached, err)
	}
	ran := false
	if g.commandIfOwner("stale", func() { ran = true }) || ran {
		t.Fatal("stale sessionId must be rejected")
	}
	if !g.commandIfOwner("active", func() { ran = true }) || !ran {
		t.Fatal("active sessionId must run")
	}
	ran = false
	if !g.commandIfOwner("", func() { ran = true }) || !ran {
		t.Fatal("empty sessionId should remain allowed for legacy callers")
	}
}

func TestParseSeekSeconds(t *testing.T) {
	for in, want := range map[string]bool{
		"0": true, "12.5": true, "1e3": true,
		"": false, "-1": false, "NaN": false, "nan": false, "Inf": false, "+Inf": false, "-Inf": false, "abc": false,
	} {
		if _, ok := parseSeekSeconds(in); ok != want {
			t.Errorf("parseSeekSeconds(%q) ok=%v, want %v", in, ok, want)
		}
	}
}

func TestCatalogIDRe(t *testing.T) {
	for in, want := range map[string]bool{
		"1440935467": true, "pl.u-abc123": true, "p.xyz": true, "i.AbC_9": true, "us": true, "a..b": true,
		"": false, ".": false, "..": false, ".hidden": false, "a/b": false, "a?b": false, "a#b": false, "a b": false,
	} {
		if got := catalogIDRe.MatchString(in); got != want {
			t.Errorf("catalogIDRe(%q) = %v, want %v", in, got, want)
		}
	}
}
