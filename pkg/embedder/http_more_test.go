package embedder

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestEmbed_OpenAIForwardsConfiguredDimensions(t *testing.T) {
	var got struct {
		Dimensions int `json:"dimensions"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,2,3]}]}`)
	}))
	defer srv.Close()

	e, err := NewHTTPEmbedder(HTTPConfig{URL: srv.URL, Dim: 3})
	if err != nil {
		t.Fatal(err)
	}
	if e.Dimensions() != 3 {
		t.Fatalf("Dimensions() = %d before any call", e.Dimensions())
	}
	if _, err := e.Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if got.Dimensions != 3 {
		t.Fatalf("request dimensions = %d, want 3", got.Dimensions)
	}
}

func TestEmbed_OpenAIDecodeErrors(t *testing.T) {
	cases := map[string]struct {
		body, want string
		inputs     int
	}{
		"bad json":     {`{"data":`, "decode openai response", 1},
		"out of range": {`{"data":[{"index":7,"embedding":[1]},{"index":7,"embedding":[2]}]}`, "index 1 out of range", 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, c.body)
			}))
			defer srv.Close()
			e, _ := NewHTTPEmbedder(HTTPConfig{URL: srv.URL})
			vecs, err := e.Embed(context.Background(), make([]string, c.inputs))
			if err == nil || !strings.Contains(err.Error(), c.want) || vecs != nil {
				t.Fatalf("got %v, %v; want error %q", vecs, err, c.want)
			}
		})
	}
}

// Items whose index is outside the batch fall back to their position.
func TestEmbed_OpenAIBadIndexFallsBackToPosition(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"index":-1,"embedding":[10]},{"index":9,"embedding":[20]}]}`)
	}))
	defer srv.Close()
	e, _ := NewHTTPEmbedder(HTTPConfig{URL: srv.URL})
	vecs, err := e.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 || vecs[0][0] != 10 || vecs[1][0] != 20 {
		t.Fatalf("vecs = %v", vecs)
	}
	if e.Dimensions() != 1 {
		t.Fatalf("learned Dimensions() = %d, want 1", e.Dimensions())
	}
}

func TestEmbed_RetriesTransportErrors(t *testing.T) {
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) < 3 {
			return nil, errors.New("connection reset")
		}
		return jsonResponse(http.StatusOK, `[[0.5]]`), nil
	})}
	e, _ := NewHTTPEmbedder(HTTPConfig{URL: "http://embed.invalid", Shape: ShapeTEI, HTTPClient: client})
	vecs, err := e.Embed(context.Background(), []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 1 || vecs[0][0] != 0.5 {
		t.Fatalf("vecs = %v", vecs)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 3", got)
	}
}

func TestEmbed_TransportErrorAfterRetries(t *testing.T) {
	errDown := errors.New("network down")
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errDown
	})}
	e, _ := NewHTTPEmbedder(HTTPConfig{URL: "http://embed.invalid", Shape: ShapeTEI, HTTPClient: client})
	_, err := e.Embed(context.Background(), []string{"x"})
	if !errors.Is(err, errDown) {
		t.Fatalf("err = %v, want the transport error", err)
	}
	if got := calls.Load(); got != defaultMaxRetries {
		t.Fatalf("calls = %d, want %d", got, defaultMaxRetries)
	}
}

// A context cancelled while waiting to retry stops the retries.
func TestEmbed_CancelDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		cancel()
		return jsonResponse(http.StatusServiceUnavailable, `busy`), nil
	})}
	e, _ := NewHTTPEmbedder(HTTPConfig{URL: "http://embed.invalid", Shape: ShapeTEI, HTTPClient: client})
	_, err := e.Embed(ctx, []string{"x"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func TestEmbed_InvalidURLFailsWithoutSending(t *testing.T) {
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return jsonResponse(http.StatusOK, `[[1]]`), nil
	})}
	e, err := NewHTTPEmbedder(HTTPConfig{URL: "http://host/%zz", Shape: ShapeTEI, HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Embed(context.Background(), []string{"x"}); err == nil || !strings.Contains(err.Error(), "invalid URL escape") {
		t.Fatalf("err = %v, want an invalid URL error", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("calls = %d, want 0", got)
	}
}
