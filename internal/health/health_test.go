package health

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func status(t *testing.T, h http.Handler, method, path string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, http.NoBody))
	return rec.Code
}

func TestHealthzIsAlwaysOK(t *testing.T) {
	p := &Probe{}
	if got := status(t, p.Handler(), http.MethodGet, "/healthz"); got != http.StatusOK {
		t.Errorf("not ready: /healthz = %d, want 200", got)
	}
	p.SetReady(true)
	if got := status(t, p.Handler(), http.MethodGet, "/healthz"); got != http.StatusOK {
		t.Errorf("ready: /healthz = %d, want 200", got)
	}
}

func TestReadyzFollowsTheProbe(t *testing.T) {
	p := &Probe{}
	h := p.Handler()

	if got := status(t, h, http.MethodGet, "/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("before ready: /readyz = %d, want 503", got)
	}
	p.SetReady(true)
	if got := status(t, h, http.MethodGet, "/readyz"); got != http.StatusOK {
		t.Errorf("ready: /readyz = %d, want 200", got)
	}
	p.SetReady(false)
	if got := status(t, h, http.MethodGet, "/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("after ready=false: /readyz = %d, want 503", got)
	}
}

func TestUnknownPathAndMethod(t *testing.T) {
	h := (&Probe{}).Handler()
	if got := status(t, h, http.MethodGet, "/nope"); got != http.StatusNotFound {
		t.Errorf("/nope = %d, want 404", got)
	}
	if got := status(t, h, http.MethodPost, "/healthz"); got != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz = %d, want 405", got)
	}
}

func TestServeAnswersThenStopsOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := &Probe{}
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ln, p.Handler()) }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/healthz", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v after the cancellation, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the cancellation")
	}
}
