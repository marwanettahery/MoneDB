// Package admin serves the administration API of a MoneDB server: what an operator
// uses to look at an instance, and to give it orders.
//
// It listens on an address of its own, apart from the one of the probes
// (/healthz and /readyz, which the kubelet calls without credentials) and from the
// one of the clients, and every request must carry a token:
//
//	Authorization: Bearer <token>
//
// It answers GET /status and POST /promote.
package admin

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/marwanettahery/MoneDB/internal/server"
)

// Node is the server that the API looks at and gives orders to. *server.Server is
// one; the tests use a fake.
type Node interface {
	// Status says what the node is (see server.Server.Status).
	Status() server.Status
	// Promote makes a primary of a replica, and returns server.ErrNotReplica for a
	// node that is not one (see server.Server.Promote).
	Promote() error
}

var _ Node = (*server.Server)(nil)

// Handler returns the HTTP handler of the administration API of node.
//
// Every request is checked first, before the path or the method are looked at, so
// that a caller without the token learns nothing: not even whether a path exists.
//
//   - A request whose Authorization header is not exactly "Bearer " followed by
//     token gets 401, with the header "WWW-Authenticate: Bearer". node is not
//     called at all. The token is compared with crypto/subtle.ConstantTimeCompare,
//     so that the time of the answer says nothing about how much of it was right.
//   - An empty token refuses every request with the same 401, whatever the header
//     (an empty header must never match an empty token). The program does not start
//     the API without a token, this is a second line of defence.
//   - GET /status answers 200 with node.Status() as JSON (Content-Type
//     application/json): {"role": ..., "flushedLSN": ..., "following": ...}. It is
//     read at every request.
//   - POST /promote is handled by handlePromote.
//   - Any other method on a path that exists answers 405 with the Allow header of
//     that path ("GET" for /status, "POST" for /promote); any other path answers 404
//     (once the token has been checked).
func Handler(token string, node Node) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		writeStatus(w, node)
	})
	mux.HandleFunc("POST /promote", handlePromote(node))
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

// handlePromote returns the handler of POST /promote: it asks node to promote
// itself, once per request, and says how it went.
//
//   - When node.Promote returns nil: 200, with node.Status() as JSON (Content-Type
//     application/json), read after the promotion so that it says "primary" and
//     follows nobody.
//   - When it returns server.ErrNotReplica (errors.Is: the node may wrap it): 409
//     Conflict. The node is a primary already; the operator can tell that apart from
//     a failure, and does not need to retry. The answer says why in its body.
//   - When it returns any other error: 500, and the body carries the message of the
//     error (the caller is authenticated, and needs the reason).
//   - node.Status() is not read when the promotion failed.
func handlePromote(node Node) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if err := node.Promote(); err != nil {
			code := http.StatusInternalServerError
			if errors.Is(err, server.ErrNotReplica) {
				code = http.StatusConflict
			}
			http.Error(w, err.Error(), code)
			return
		}
		writeStatus(w, node)
	}
}

// writeStatus answers with node.Status() as JSON.
func writeStatus(w http.ResponseWriter, node Node) {
	w.Header().Set("Content-Type", "application/json")
	// The headers are already sent: a failed write leaves nothing useful to do.
	_ = json.NewEncoder(w).Encode(node.Status())
}
