package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/server"
)

const token = "s3cret-token"

var replica = server.Status{Role: server.RoleReplica, FlushedLSN: 4242, Following: "primary-0:5434"}

// fakeNode is a Node that counts what it is asked. Promote fails with promoteErr
// when it is set; otherwise it makes the node a primary that follows nobody.
type fakeNode struct {
	current     server.Status
	promoteErr  error
	statusReads int
	promotions  int
}

func (n *fakeNode) Status() server.Status {
	n.statusReads++
	return n.current
}

func (n *fakeNode) Promote() error {
	n.promotions++
	if n.promoteErr != nil {
		return n.promoteErr
	}
	n.current.Role = server.RolePrimary
	n.current.Following = ""
	return nil
}

func newReplica() *fakeNode { return &fakeNode{current: replica} }

// call sends one request to h. A non-empty authorization is sent as the
// Authorization header.
func call(h http.Handler, method, path, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func bearer(t string) string { return "Bearer " + t }

func decodeStatus(t *testing.T, rec *httptest.ResponseRecorder) server.Status {
	t.Helper()
	var got server.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("the body is not JSON: %v\n%s", err, rec.Body)
	}
	return got
}

// TestStatusAnswersWithTheStatusOfTheServer : 200, JSON, the status that the
// node gives.
func TestStatusAnswersWithTheStatusOfTheServer(t *testing.T) {
	rec := call(Handler(token, newReplica()), http.MethodGet, "/status", bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if got := decodeStatus(t, rec); got != replica {
		t.Errorf("status = %+v, want %+v", got, replica)
	}
}

// TestStatusJSONFields : the names that the operator reads, and "following" left out
// for a primary.
func TestStatusJSONFields(t *testing.T) {
	fields := func(s server.Status) map[string]any {
		rec := call(Handler(token, &fakeNode{current: s}), http.MethodGet, "/status", bearer(token))
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("not JSON: %v", err)
		}
		return m
	}
	m := fields(replica)
	if m["role"] != "replica" || m["flushedLSN"] != float64(4242) || m["following"] != "primary-0:5434" {
		t.Errorf("fields of a replica = %v", m)
	}
	m = fields(server.Status{Role: server.RolePrimary, FlushedLSN: 7})
	if m["role"] != "primary" || m["flushedLSN"] != float64(7) {
		t.Errorf("fields of a primary = %v", m)
	}
	if _, ok := m["following"]; ok {
		t.Errorf("a primary has a \"following\" field: %v", m)
	}
}

// TestStatusIsReadAtEveryRequest : nothing is kept from one request to the next.
func TestStatusIsReadAtEveryRequest(t *testing.T) {
	node := &fakeNode{current: server.Status{Role: server.RolePrimary}}
	h := Handler(token, node)
	for _, want := range []uint64{1, 2, 9} {
		node.current.FlushedLSN = want
		if got := decodeStatus(t, call(h, http.MethodGet, "/status", bearer(token))); got.FlushedLSN != want {
			t.Errorf("flushedLSN = %d, want %d", got.FlushedLSN, want)
		}
	}
}

// TestRequestsWithoutTheTokenAreRefused : whatever is wrong with the header, 401,
// and the node is not touched: not read, and above all not promoted.
func TestRequestsWithoutTheTokenAreRefused(t *testing.T) {
	cases := map[string]string{
		"no header":                "",
		"wrong token":              bearer("other-token"),
		"the beginning of it":      bearer(token[:len(token)-1]),
		"the token and more":       bearer(token + "x"),
		"no Bearer":                token,
		"another scheme":           "Basic " + token,
		"Bearer and nothing after": "Bearer ",
	}
	requests := [][2]string{{http.MethodGet, "/status"}, {http.MethodPost, "/promote"}}
	for name, header := range cases {
		for _, req := range requests {
			t.Run(name+" "+req[1], func(t *testing.T) {
				node := newReplica()
				rec := call(Handler(token, node), req[0], req[1], header)
				if rec.Code != http.StatusUnauthorized {
					t.Errorf("status code = %d, want 401", rec.Code)
				}
				if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
					t.Errorf("WWW-Authenticate = %q, want Bearer", got)
				}
				if node.statusReads != 0 || node.promotions != 0 {
					t.Errorf("a refused request touched the node: %d reads, %d promotions",
						node.statusReads, node.promotions)
				}
				if strings.Contains(rec.Body.String(), "flushedLSN") || strings.Contains(rec.Body.String(), "primary-0") {
					t.Errorf("the answer leaks the status: %s", rec.Body)
				}
			})
		}
	}
}

// TestWithoutAConfiguredTokenNothingIsServed : an empty header must not match an
// empty token, and nothing is promoted.
func TestWithoutAConfiguredTokenNothingIsServed(t *testing.T) {
	node := newReplica()
	h := Handler("", node)
	for _, header := range []string{"", "Bearer ", "Bearer", bearer("anything")} {
		for _, req := range [][2]string{{http.MethodGet, "/status"}, {http.MethodPost, "/promote"}} {
			if rec := call(h, req[0], req[1], header); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with header %q: status code = %d, want 401", req[0], req[1], header, rec.Code)
			}
		}
	}
	if node.promotions != 0 {
		t.Errorf("the node was promoted %d times by requests without a valid token", node.promotions)
	}
}

// TestOnlyTheRightMethodIsAllowed : 405 and the allowed method, but only for a caller
// that has the token.
func TestOnlyTheRightMethodIsAllowed(t *testing.T) {
	cases := []struct{ path, allowed, wrong string }{
		{"/status", http.MethodGet, http.MethodPost},
		{"/status", http.MethodGet, http.MethodDelete},
		{"/promote", http.MethodPost, http.MethodGet},
		{"/promote", http.MethodPost, http.MethodPut},
	}
	for _, c := range cases {
		node := newReplica()
		h := Handler(token, node)
		rec := call(h, c.wrong, c.path, bearer(token))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s with the token: status code = %d, want 405", c.wrong, c.path, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); !strings.Contains(allow, c.allowed) {
			t.Errorf("%s %s: Allow = %q, want %s", c.wrong, c.path, allow, c.allowed)
		}
		if node.promotions != 0 {
			t.Errorf("%s %s promoted the node", c.wrong, c.path)
		}
		if rec := call(h, c.wrong, c.path, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without the token: status code = %d, want 401", c.wrong, c.path, rec.Code)
		}
	}
}

// TestUnknownPathsAreNotFound : 404 with the token, 401 without: a caller without the
// token cannot tell which paths exist.
func TestUnknownPathsAreNotFound(t *testing.T) {
	h := Handler(token, newReplica())
	if rec := call(h, http.MethodGet, "/nothing-here", bearer(token)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path with the token: status code = %d, want 404", rec.Code)
	}
	for _, path := range []string{"/nothing-here", "/status", "/promote"} {
		if rec := call(h, http.MethodGet, path, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without the token: status code = %d, want 401", path, rec.Code)
		}
	}
}

// TestPromoteMakesAPrimaryAndSaysSo : 200, JSON, the status read after the
// promotion, and exactly one promotion.
func TestPromoteMakesAPrimaryAndSaysSo(t *testing.T) {
	node := newReplica()
	rec := call(Handler(token, node), http.MethodPost, "/promote", bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200\n%s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	want := server.Status{Role: server.RolePrimary, FlushedLSN: replica.FlushedLSN}
	if got := decodeStatus(t, rec); got != want {
		t.Errorf("status = %+v, want %+v (the status after the promotion)", got, want)
	}
	if node.promotions != 1 {
		t.Errorf("promotions = %d, want 1", node.promotions)
	}
}

// TestPromoteOfAPrimaryIsAConflict : 409, also when the node wraps the error; the
// status is not read.
func TestPromoteOfAPrimaryIsAConflict(t *testing.T) {
	for name, err := range map[string]error{
		"plain":   server.ErrNotReplica,
		"wrapped": fmt.Errorf("promote: %w", server.ErrNotReplica),
	} {
		t.Run(name, func(t *testing.T) {
			node := &fakeNode{current: server.Status{Role: server.RolePrimary}, promoteErr: err}
			rec := call(Handler(token, node), http.MethodPost, "/promote", bearer(token))
			if rec.Code != http.StatusConflict {
				t.Errorf("status code = %d, want 409", rec.Code)
			}
			if strings.TrimSpace(rec.Body.String()) == "" {
				t.Error("the answer does not say why")
			}
			if node.statusReads != 0 {
				t.Errorf("the status was read %d times after a failed promotion", node.statusReads)
			}
		})
	}
}

// TestPromoteThatFailsIsAnErrorThatSaysWhy : 500, and the message of the error.
func TestPromoteThatFailsIsAnErrorThatSaysWhy(t *testing.T) {
	node := &fakeNode{current: replica, promoteErr: errors.New("recovery: page 12 is corrupt")}
	rec := call(Handler(token, node), http.MethodPost, "/promote", bearer(token))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status code = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "page 12 is corrupt") {
		t.Errorf("the answer does not carry the error: %q", rec.Body)
	}
	if node.statusReads != 0 {
		t.Errorf("the status was read %d times after a failed promotion", node.statusReads)
	}
}
