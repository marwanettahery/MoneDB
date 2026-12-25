package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marwanettahery/MoneDB/internal/server"
)

const token = "s3cret-token"

var replica = server.Status{Role: server.RoleReplica, FlushedLSN: 4242, Following: "primary-0:5434"}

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

func fixed(s server.Status) func() server.Status { return func() server.Status { return s } }

// TestStatusAnswersWithTheStatusOfTheServer : 200, JSON, the status that the
// function gives.
func TestStatusAnswersWithTheStatusOfTheServer(t *testing.T) {
	rec := call(Handler(token, fixed(replica)), http.MethodGet, "/status", bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var got server.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("the body is not JSON: %v\n%s", err, rec.Body)
	}
	if got != replica {
		t.Errorf("status = %+v, want %+v", got, replica)
	}
}

// TestStatusJSONFields : the names that the operator reads, and "following" left out
// for a primary.
func TestStatusJSONFields(t *testing.T) {
	fields := func(s server.Status) map[string]any {
		rec := call(Handler(token, fixed(s)), http.MethodGet, "/status", bearer(token))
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
	lsn := uint64(1)
	h := Handler(token, func() server.Status { return server.Status{Role: server.RolePrimary, FlushedLSN: lsn} })
	for _, want := range []uint64{1, 2, 9} {
		lsn = want
		var got server.Status
		_ = json.Unmarshal(call(h, http.MethodGet, "/status", bearer(token)).Body.Bytes(), &got)
		if got.FlushedLSN != want {
			t.Errorf("flushedLSN = %d, want %d", got.FlushedLSN, want)
		}
	}
}

// TestRequestsWithoutTheTokenAreRefused : whatever is wrong with the header, 401,
// the status is not read and nothing of it is in the answer.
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
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			reads := 0
			h := Handler(token, func() server.Status { reads++; return replica })
			rec := call(h, http.MethodGet, "/status", header)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("status code = %d, want 401", rec.Code)
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Errorf("WWW-Authenticate = %q, want Bearer", got)
			}
			if reads != 0 {
				t.Errorf("the status was read %d times for a refused request", reads)
			}
			if strings.Contains(rec.Body.String(), "flushedLSN") || strings.Contains(rec.Body.String(), "primary-0") {
				t.Errorf("the answer leaks the status: %s", rec.Body)
			}
		})
	}
}

// TestWithoutAConfiguredTokenNothingIsServed : an empty header must not match an
// empty token.
func TestWithoutAConfiguredTokenNothingIsServed(t *testing.T) {
	h := Handler("", fixed(replica))
	for _, header := range []string{"", "Bearer ", "Bearer", bearer("anything")} {
		if rec := call(h, http.MethodGet, "/status", header); rec.Code != http.StatusUnauthorized {
			t.Errorf("header %q: status code = %d, want 401", header, rec.Code)
		}
	}
}

// TestOnlyGETIsAllowed : 405 and the allowed method, but only for a caller that has
// the token.
func TestOnlyGETIsAllowed(t *testing.T) {
	h := Handler(token, fixed(replica))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := call(h, method, "/status", bearer(token))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s with the token: status code = %d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); !strings.Contains(allow, "GET") {
			t.Errorf("%s: Allow = %q, want GET", method, allow)
		}
		if rec := call(h, method, "/status", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without the token: status code = %d, want 401", method, rec.Code)
		}
	}
}

// TestUnknownPathsAreNotFound : 404 with the token, 401 without: a caller without the
// token cannot tell which paths exist.
func TestUnknownPathsAreNotFound(t *testing.T) {
	h := Handler(token, fixed(replica))
	if rec := call(h, http.MethodGet, "/nothing-here", bearer(token)); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path with the token: status code = %d, want 404", rec.Code)
	}
	for _, path := range []string{"/nothing-here", "/status"} {
		if rec := call(h, http.MethodGet, path, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without the token: status code = %d, want 401", path, rec.Code)
		}
	}
}
