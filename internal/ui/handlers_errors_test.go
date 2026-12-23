package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/internal/store"
)

// newClosedStoreServer returns a Server whose store has already been
// closed, so every query it makes fails.
func newClosedStoreServer(t *testing.T) *Server {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "traces.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(s, Options{DBPath: "/tmp/closed.db"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestHandlers_StoreFailureIs500(t *testing.T) {
	t.Parallel()
	srv := newClosedStoreServer(t)
	cases := []struct {
		path     string
		wantCT   string
		wantBody string
	}{
		{"/", "text/html", "list runs"},
		{"/runs/r1", "text/html", "load spans"},
		{"/runs/r1/steps", "text/html", "load spans"},
		{"/runs/r1/spans/s1", "text/html", "load spans"},
		{"/api/runs", "application/json", "database is closed"},
		{"/api/runs/r1/spans", "application/json", "database is closed"},
		{"/api/runs/r1/spans/s1", "application/json", "database is closed"},
		{"/api/stream/runs", "text/plain", "stream: seed cursor"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, loopbackReq(http.MethodGet, c.path, nil))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", c.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, c.wantCT) {
			t.Errorf("%s: Content-Type = %q, want %s", c.path, ct, c.wantCT)
		}
		body := rec.Body.String()
		if !strings.Contains(body, c.wantBody) {
			t.Errorf("%s: body missing %q: %s", c.path, c.wantBody, body)
		}
		if c.wantCT == "application/json" {
			var payload map[string]string
			if err := json.Unmarshal([]byte(body), &payload); err != nil || payload["error"] == "" {
				t.Errorf("%s: body is not a JSON error envelope: %s", c.path, body)
			}
		}
	}
}

// The graph viewer treats store errors as "no data" rather than failing
// the page: it still renders, without a graph.
func TestGraphPage_StoreFailureRendersEmptyViewer(t *testing.T) {
	t.Parallel()
	srv := newClosedStoreServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, loopbackReq(http.MethodGet, "/graph?run=r1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "No execution graph recorded for run <code>r1</code>") {
		t.Errorf("expected the no-spec placeholder for r1: %s", rec.Body.String())
	}
}

// Handlers reached without their path wildcards (e.g. mounted on another
// mux) must answer 404 rather than query the store with an empty id.
func TestHandlers_MissingPathValuesAre404(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t)
	cases := []struct {
		name    string
		handler http.HandlerFunc
		values  map[string]string
	}{
		{"run", srv.handleRun, nil},
		{"run steps", srv.handleRunSteps, nil},
		{"span without ids", srv.handleSpan, nil},
		{"span without span id", srv.handleSpan, map[string]string{"runID": "run-happy"}},
		{"api run spans", srv.handleAPIRunSpans, nil},
		{"api span without ids", srv.handleAPISpan, nil},
		{"api span without span id", srv.handleAPISpan, map[string]string{"runID": "run-happy"}},
	}
	for _, c := range cases {
		req := loopbackReq(http.MethodGet, "/", nil)
		for k, v := range c.values {
			req.SetPathValue(k, v)
		}
		rec := httptest.NewRecorder()
		c.handler(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", c.name, rec.Code)
		}
	}
}

func TestAPISpan_NotInRun(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	// r2 exists, but in run-bad, not run-happy.
	srv.ServeHTTP(rec, loopbackReq(http.MethodGet, "/api/runs/run-happy/spans/r2", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	var payload map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if want := `span "r2" not in run "run-happy"`; payload["error"] != want {
		t.Errorf("error = %q, want %q", payload["error"], want)
	}
}

func TestServeHTTP_AllowedHostsExtendTheGuard(t *testing.T) {
	t.Parallel()
	srv, err := NewServer(openTestStore(t), Options{AllowedHosts: []string{"dash.internal"}})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]int{
		"dash.internal":       http.StatusOK,
		"dash.internal:8080":  http.StatusOK,
		"other.internal:8080": http.StatusForbidden,
	}
	for host, want := range cases {
		req := loopbackReq(http.MethodGet, "/healthz", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("host %q: status = %d, want %d", host, rec.Code, want)
		}
	}
}

func TestListenAndServe_InvalidAddress(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t)
	called := false
	err := srv.ListenAndServe(context.Background(), "127.0.0.1:99999", func(string) { called = true })
	if err == nil || !strings.Contains(err.Error(), "ui: listen 127.0.0.1:99999") {
		t.Fatalf("ListenAndServe error = %v, want a listen failure", err)
	}
	if called {
		t.Error("resolved must not be called when listening fails")
	}
}
