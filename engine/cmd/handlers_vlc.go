package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"engine/core/vlc"
	"engine/internal/vlog"
)

// alacCacheVersion is bumped whenever a bug fix changes which bytes are written
// to the ALAC disk cache. On mismatch, all *-alac.m4a files are deleted so VLC
// never replays a fragment-0 that was written by the old, broken key path.
const alacCacheVersion = "cbcs-fairplay-rotation-v11-quality-tiers"

// invalidateALACCacheIfStale deletes every committed ALAC cache file when the
// on-disk version marker does not match alacCacheVersion. This is a one-time
// migration on first startup after a decryption fix.
func invalidateALACCacheIfStale(cacheDir string) {
	verFile := filepath.Join(cacheDir, ".alac_ver")
	if data, err := os.ReadFile(verFile); err == nil && strings.TrimSpace(string(data)) == alacCacheVersion {
		return
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return
	}
	deleted := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), "-alac.m4a") {
			if removeErr := os.Remove(filepath.Join(cacheDir, e.Name())); removeErr == nil {
				deleted++
			}
		}
	}
	if deleted > 0 {
		log.Printf("[vlc] invalidated %d stale ALAC cache file(s) (FairPlay key fix)", deleted)
	}
	_ = os.WriteFile(verFile, []byte(alacCacheVersion), 0o644)
}

func decodeOptionalSessionID(w http.ResponseWriter, r *http.Request) (string, error) {
	if r.Body == nil {
		return "", nil
	}
	var req struct {
		SessionID string `json:"sessionId"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return req.SessionID, nil
}

func (s *APIServer) handleVLCLoad(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
		AssetID   string `json:"assetId"`
		StartMs   int64  `json:"startMs"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.SessionID == "" {
		http.Error(w, "sessionId required", http.StatusBadRequest)
		return
	}
	sess, ok := s.pm.GetSession(req.SessionID)
	if !ok {
		http.Error(w, "session not found or expired", http.StatusNotFound)
		return
	}
	// The player is about to wait on this asset's bytes: let its download go first.
	// Nothing to protect when the file is cached or the download is already well ahead.
	qualifier := audioCacheQualifier(sess)
	hold := s.diskCache != nil
	if s.diskCache != nil {
		if _, cached := s.diskCache.Path(sess.AssetID, qualifier); cached {
			hold = false
		} else if spw := s.diskCache.GetStreaming(sess.AssetID, qualifier); spw != nil && spw.Written() >= alacStartBytes {
			hold = false
		}
	}
	cacheKey := audioCacheKey{sess.AssetID, qualifier}
	loadGeneration, loadCtx := s.vlcGate.beginLoad(r.Context(), func() {
		s.alac.Foreground(cacheKey, hold)
	})
	keepForeground := false
	defer func() {
		s.vlcGate.finishLoad(loadGeneration, func() {
			if !keepForeground {
				s.alac.done(cacheKey)
			}
		})
	}()
	src, err := s.openVLCSource(req.SessionID, cacheKey)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	prebuffer, streaming := src.(interface {
		WaitForBytes(context.Context, int64) error
	})
	if src != nil {
		defer func() {
			// LoadSource takes ownership even when the player returns an error.
			if src != nil {
				src.Abort()
				src.Close()
			}
		}()
		vlog.Printf("[vlc] load in-process session=%s startMs=%d", req.SessionID, req.StartMs)
		// Do not let libvlc start decoding on the first few hundred kilobytes.
		// An active StreamingReader supplies data as the foreground download
		// grows; starting sooner makes VLC alternate between decoding and running
		// dry, audible as sputtering at the beginning of an ALAC track.
		if streaming {
			ctx, cancel := context.WithTimeout(loadCtx, 8*time.Second)
			const vlcStartupBytes = 512 << 10
			err := prebuffer.WaitForBytes(ctx, vlcStartupBytes)
			cancel()
			if loadCtx.Err() != nil {
				if r.Context().Err() == nil {
					http.Error(w, "load superseded", http.StatusConflict)
				}
				return
			}
			if err != nil && err != context.DeadlineExceeded {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
		}
	}
	attached, loadErr := s.vlcGate.loadIfCurrent(loadCtx, loadGeneration, req.SessionID, func() error {
		if src != nil {
			playerSource := src
			src = nil
			if err := s.vlcPlayer.LoadSource(playerSource); err != nil {
				return err
			}
			keepForeground = streaming
		} else {
			url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/playback/%s/audio", s.port, req.SessionID)
			log.Printf("[vlc] load url=%s startMs=%d (no disk cache)", url, req.StartMs)
			if err := s.vlcPlayer.Load(url); err != nil {
				return err
			}
		}
		if req.StartMs > 0 {
			s.vlcPlayer.SetTime(req.StartMs)
			log.Printf("[vlc] SetTime startMs=%d queued after load", req.StartMs)
		}
		return nil
	})
	if r.Context().Err() != nil {
		return
	}
	if !attached {
		http.Error(w, "load superseded", http.StatusConflict)
		return
	}
	if loadErr != nil {
		http.Error(w, loadErr.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

func (s *APIServer) handleVLCPause(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	sessionID, err := decodeOptionalSessionID(w, r)
	if err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !s.vlcGate.commandIfOwner(sessionID, func() {
		s.vlcPlayer.Pause()
	}) {
		http.Error(w, "session does not own the player", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *APIServer) handleVLCResume(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	sessionID, err := decodeOptionalSessionID(w, r)
	if err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !s.vlcGate.commandIfOwner(sessionID, func() {
		s.vlcPlayer.Resume()
	}) {
		http.Error(w, "session does not own the player", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *APIServer) handleVLCTime(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	posMs, lengthMs, state := s.vlcPlayer.Time()
	volume, muted := s.vlcPlayer.Volume()
	writeJSON(w, http.StatusOK, map[string]any{
		"posMs":    posMs,
		"lengthMs": lengthMs,
		"state":    state,
		"volume":   volume, // live mixer state, from PR #1 (https://github.com/Kapy2003/Kapple_Music/pull/1)
		"muted":    muted,
		// eof: the source ended cleanly, so an "ended" state is the real end of the data, not a failed read.
		"eof": s.vlcPlayer.SourceEnded(),
	})
}

func (s *APIServer) handleVLCSeek(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		PosMs     int64  `json:"posMs"`
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	log.Printf("[vlc seek] API recv posMs=%d sessionId=%s", req.PosMs, req.SessionID)
	// Seek within the current source without stopping and restarting VLC.
	if !s.vlcGate.seekIfOwner(req.SessionID, func() {
		s.vlcPlayer.SetTime(req.PosMs)
	}) {
		http.Error(w, "session does not own the player", http.StatusConflict)
		return
	}

	log.Printf("[vlc seek] SetTime posMs=%d dispatched", req.PosMs)
	writeJSON(w, http.StatusOK, map[string]any{"actualStartMs": req.PosMs})
}

func (s *APIServer) handleVLCStop(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	s.vlcGate.stop(func() {
		s.alac.Foreground(audioCacheKey{}, false)
		s.vlcPlayer.Stop()
	})
	w.WriteHeader(http.StatusOK)
}

func (s *APIServer) handleVLCVolume(w http.ResponseWriter, r *http.Request) {
	if s.vlcPlayer == nil {
		http.Error(w, "libvlc not available", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Volume int `json:"volume"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.vlcPlayer.SetVolume(req.Volume)
	w.WriteHeader(http.StatusOK)
}

// openVLCSource returns a libvlc callback source for the session's audio:
// the committed cache file, a reader on the in-progress download, or a
// freshly started download. Returns (nil, nil) when no cache reader can be
// had, in which case the caller falls back to the loopback HTTP endpoint.
func (s *APIServer) openVLCSource(id string, key audioCacheKey) (vlc.Source, error) {
	if s.diskCache == nil {
		return nil, nil
	}
	// A download can commit between the checks below; retry once to pick up
	// the committed file.
	for range 2 {
		if f, ok := s.diskCache.Get(key.assetID, key.codec); ok {
			fi, err := f.Stat()
			if err != nil {
				f.Close()
				return nil, err
			}
			return &fileSource{File: f, size: fi.Size()}, nil
		}
		if spw := s.diskCache.GetStreaming(key.assetID, key.codec); spw != nil {
			if r := spw.NewReaderIfActive(); r != nil {
				return r, nil
			}
			continue
		}
		spw, err := s.diskCache.BeginStreamingPut(key.assetID, key.codec)
		if err != nil {
			return nil, err
		}
		if spw != nil {
			r := spw.NewReader()
			s.startCacheDownload(id, key, spw)
			return r, nil
		}
	}
	// A non-streaming precache holds the key; the HTTP endpoint streams uncached.
	return nil, nil
}

// fileSource adapts a committed cache file to vlc.Source. Reads never block,
// so Abort is a no-op.
type fileSource struct {
	*os.File
	size int64
}

func (f *fileSource) Size() int64 { return f.size }
func (f *fileSource) Abort()      {}
func (f *fileSource) Close()      { f.File.Close() }

var _ vlc.Source = (*fileSource)(nil)
