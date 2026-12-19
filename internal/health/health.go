// Package health serves the liveness and readiness probes of the server over
// HTTP, so that an orchestrator (Kubernetes, Docker) can tell what state the
// process is in.
//
// The database itself speaks a TCP text protocol, which a probe cannot use: the
// probes live on their own listener.
//
//   - /healthz (liveness): 200 as long as the process runs and can answer. If it
//     fails, the orchestrator restarts the process.
//   - /readyz (readiness): 200 only while the server can take clients: 503 while
//     the log is being replayed at startup, and again as soon as the shutdown
//     begins. If it fails, the orchestrator stops sending clients, and does not
//     restart anything.
package health

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// shutdownTimeout is how long Serve waits for the running requests when its
// context is canceled.
const shutdownTimeout = 5 * time.Second

// Probe holds the readiness of the server. The zero value is "not ready" and is
// ready to use. It is safe for concurrent use.
type Probe struct {
	ready atomic.Bool
}

// SetReady tells whether the server can take clients.
func (p *Probe) SetReady(ready bool) { p.ready.Store(ready) }

// Handler returns the HTTP handler of the two probes.
func (p *Probe) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !p.ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	return mux
}

// Serve serves h on ln until ctx is canceled, then stops gracefully: the
// requests in progress get shutdownTimeout to finish. It owns ln and always
// closes it. A stop caused by the cancellation returns nil.
func Serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}

	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	})
	defer stop()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
