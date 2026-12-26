// Package admin serves the administration API of a MoneDB server: what an operator
// uses to look at an instance, and to give it orders.
//
// It listens on an address of its own, apart from the one of the probes
// (/healthz and /readyz, which the kubelet calls without credentials) and from the
// one of the clients, and every request must carry a token:
//
//	Authorization: Bearer <token>
//
// It answers GET /status, POST /promote, POST /follow and POST /fence.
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
	// Follow makes a replica follow the primary at addr, the replication address
	// of a server (see server.Server.Follow). It returns server.ErrNotReplica for a
	// node that is not a replica and server.ErrNoPrimaryAddress for an empty addr.
	Follow(addr string) error
	// Fence makes the node refuse every write, for good (see server.Server.Fence).
	Fence() error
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
//   - POST /promote and POST /fence are orders without a body (handleOrder), and
//     POST /follow is handled by handleFollow.
//   - Any other method on a path that exists answers 405 with the Allow header of
//     that path ("GET" for /status, "POST" for the others); any other path answers
//     404 (once the token has been checked).
func Handler(token string, node Node) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		writeStatus(w, node)
	})
	mux.HandleFunc("POST /promote", handleOrder(node, node.Promote))
	mux.HandleFunc("POST /fence", handleOrder(node, node.Fence))
	mux.HandleFunc("POST /follow", handleFollow(node))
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

// handleOrder returns the handler of an order that takes no body (POST /promote,
// POST /fence): it gives the order to node, once per request, and says how it went.
//
//   - When order returns nil: 200, with node.Status() as JSON (Content-Type
//     application/json), read after the order so that it shows its effect (a
//     primary that follows nobody, a server that is fenced).
//   - When it returns an error: the answer of writeOrderError.
//   - node.Status() is not read when the order failed.
func handleOrder(node Node, order func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if err := order(); err != nil {
			writeOrderError(w, err)
			return
		}
		writeStatus(w, node)
	}
}

// maxFollowBodySize is the most that handleFollow reads of a request: an address
// is a few dozen bytes, and the API must not read what a caller decides to send.
const maxFollowBodySize = 1 << 10

// handleFollow returns the handler of POST /follow: it asks node to follow the
// primary that the body names, once per request, and says how it went.
//
// The body is one JSON object, {"primary": "<host:port>"}, the replication address
// of the primary to follow.
//
//   - A body that is not that answers 400, and node.Follow is not called: it is
//     not valid JSON, it has a field that is not "primary" (a typo must not be
//     ignored: "primry" would leave the replica where it is), "primary" is not a
//     string, there is something after the object, it is longer than
//     maxFollowBodySize, or "primary" is missing or empty. The answer says why.
//   - Otherwise node.Follow is called with the address.
//   - When it returns nil: 200, with node.Status() as JSON (Content-Type
//     application/json), read after the order so that it says which primary the
//     replica follows.
//   - When it returns an error: the answer of writeOrderError.
//   - node.Status() is not read when the order failed.
func handleFollow(node Node) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var order struct {
			Primary string `json:"primary"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFollowBodySize))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&order); err != nil {
			http.Error(w, "bad body: "+err.Error(), http.StatusBadRequest)
			return
		}
		// Decode stops after the first object: what follows it is not ours to ignore.
		if decoder.More() {
			http.Error(w, "bad body: something after the object", http.StatusBadRequest)
			return
		}
		if order.Primary == "" {
			http.Error(w, "bad body: primary is missing or empty", http.StatusBadRequest)
			return
		}
		if err := node.Follow(order.Primary); err != nil {
			writeOrderError(w, err)
			return
		}
		writeStatus(w, node)
	}
}

// writeOrderError answers an order that the node refused or could not do. The
// caller is authenticated, so the answer says why in its body.
//
//   - server.ErrNotReplica or server.ErrFenced (errors.Is: the node may wrap
//     them): 409 Conflict. The node is not in a state where it can do what is
//     asked; the operator can tell that apart from a failure, and does not need to
//     retry.
//   - server.ErrNoPrimaryAddress (errors.Is): 400 Bad Request.
//   - Any other error: 500.
func writeOrderError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, server.ErrNotReplica), errors.Is(err, server.ErrFenced):
		code = http.StatusConflict
	case errors.Is(err, server.ErrNoPrimaryAddress):
		code = http.StatusBadRequest
	}
	http.Error(w, err.Error(), code)
}

// writeStatus answers with node.Status() as JSON.
func writeStatus(w http.ResponseWriter, node Node) {
	w.Header().Set("Content-Type", "application/json")
	// The headers are already sent: a failed write leaves nothing useful to do.
	_ = json.NewEncoder(w).Encode(node.Status())
}
