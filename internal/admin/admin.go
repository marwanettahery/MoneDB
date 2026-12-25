// Package admin serves the administration API of a MoneDB server: what an operator
// uses to look at an instance, and later to give it orders.
//
// It listens on an address of its own, apart from the one of the probes
// (/healthz and /readyz, which the kubelet calls without credentials) and from the
// one of the clients, and every request must carry a token:
//
//	Authorization: Bearer <token>
//
// For now it only answers GET /status.
package admin

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"

	"github.com/marwanettahery/MoneDB/internal/server"
)

// Handler returns the HTTP handler of the administration API. status is called at
// every GET /status, to read the current state of the server.
//
// Every request is checked first, before the path or the method are looked at, so
// that a caller without the token learns nothing: not even whether a path exists.
//
//   - A request whose Authorization header is not exactly "Bearer " followed by
//     token gets 401, with the header "WWW-Authenticate: Bearer". status is not
//     called. The token is compared with crypto/subtle.ConstantTimeCompare, so that
//     the time of the answer says nothing about how much of it was right.
//   - An empty token refuses every request with the same 401, whatever the header
//     (an empty header must never match an empty token). The program does not start
//     the API without a token, this is a second line of defence.
//   - GET /status answers 200 with the Status as JSON (Content-Type
//     application/json): {"role": ..., "flushedLSN": ..., "following": ...}.
//   - Any other method on /status answers 405 with "Allow: GET"; any other path
//     answers 404 (once the token has been checked).
func Handler(token string, status func() server.Status) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// The headers are already sent: a failed write leaves nothing useful to do.
		_ = json.NewEncoder(w).Encode(status())
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := "Bearer " + token
		provided := r.Header.Get("Authorization")
		if token == "" || subtle.ConstantTimeCompare(
			[]byte(provided),
			[]byte(expected),
		) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// Authentication succeeded: let the mux handle routing.
		mux.ServeHTTP(w, r)
	})
}
