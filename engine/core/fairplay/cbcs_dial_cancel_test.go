package fairplay

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type blockingDialer struct {
	canceled atomic.Bool
	closed   atomic.Bool
	connNow  bool
}

type trackCloseConn struct {
	net.Conn
	closed *atomic.Bool
}

func (c *trackCloseConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func (d *blockingDialer) DialCBCS(ctx context.Context) (net.Conn, error) {
	if d.connNow {
		c1, c2 := net.Pipe()
		c2.Close()
		return &trackCloseConn{Conn: c1, closed: &d.closed}, nil
	}
	<-ctx.Done()
	d.canceled.Store(true)
	return nil, ctx.Err()
}

func TestCBCSStreamAttemptCancelsParallelDialOnHTTPFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	t.Run("streamAttempt cancels hanging dial", func(t *testing.T) {
		d := &blockingDialer{}
		s := &cbcsSource{adamID: "1", dialer: d, fileURL: srv.URL}
		start := time.Now()
		err := s.streamAttempt(context.Background(), &bytes.Buffer{})
		if err == nil {
			t.Fatal("expected HTTP 500 error")
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("streamAttempt waited too long: %v", time.Since(start))
		}
		if !d.canceled.Load() {
			t.Fatal("expected parallel DialCBCS context to be canceled when HTTP failed")
		}
	})

	t.Run("streamAttemptSkip cancels hanging dial", func(t *testing.T) {
		d := &blockingDialer{}
		s := &cbcsSkipSource{adamID: "1", dialer: d, fileURL: srv.URL}
		start := time.Now()
		err := s.streamAttemptSkip(context.Background(), &bytes.Buffer{})
		if err == nil {
			t.Fatal("expected HTTP 500 error")
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("streamAttemptSkip waited too long: %v", time.Since(start))
		}
		if !d.canceled.Load() {
			t.Fatal("expected parallel DialCBCS context to be canceled when HTTP failed")
		}
	})

	t.Run("unused dialed conn is closed on HTTP failure", func(t *testing.T) {
		d := &blockingDialer{connNow: true}
		s := &cbcsSource{adamID: "1", dialer: d, fileURL: srv.URL}
		if err := s.streamAttempt(context.Background(), &bytes.Buffer{}); err == nil {
			t.Fatal("expected HTTP 500 error")
		}
		if !d.closed.Load() {
			t.Fatal("expected unused DRM net.Conn to be closed on HTTP error")
		}
	})
}
