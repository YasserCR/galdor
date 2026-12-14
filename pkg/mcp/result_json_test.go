package mcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/mcp"
)

// TestAsRegistry_ToolResultJSON checks what a registry tool returns for
// each shape of tools/call result a server can send.
func TestAsRegistry_ToolResultJSON(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		result string // the tools/call result object
		want   string // the tool's JSON output, compacted
	}{
		{
			name:   "object text is returned as is",
			result: `{"content":[{"type":"text","text":" {\"sum\": 42} \n"}]}`,
			want:   `{"sum":42}`,
		},
		{
			name:   "array text is returned as is",
			result: `{"content":[{"type":"text","text":"[1,2,3]"}]}`,
			want:   `[1,2,3]`,
		},
		{
			name:   "prose is wrapped",
			result: `{"content":[{"type":"text","text":"all good"}]}`,
			want:   `{"text":"all good"}`,
		},
		{
			name:   "a scalar is wrapped",
			result: `{"content":[{"type":"text","text":"42"}]}`,
			want:   `{"text":"42"}`,
		},
		{
			name:   "broken JSON is wrapped",
			result: `{"content":[{"type":"text","text":"{\"sum\": 42"}]}`,
			want:   `{"text":"{\"sum\": 42"}`,
		},
		{
			name:   "two JSON parts are wrapped",
			result: `{"content":[{"type":"text","text":"{\"a\":1}"},{"type":"text","text":"{\"b\":2}"}]}`,
			want:   `{"text":"{\"a\":1}\n{\"b\":2}"}`,
		},
		{
			name:   "structured content wins",
			result: `{"content":[{"type":"text","text":"{\"x\":1}"}],"structuredContent":{"x":2}}`,
			want:   `{"x":2}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var m struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				_ = json.Unmarshal(body, &m)
				w.Header().Set("Content-Type", "application/json")
				result := `{"resultType":"complete","ttlMs":0,"cacheScope":"public","tools":[{"name":"probe","inputSchema":{"type":"object"}}]}`
				if m.Method == "tools/call" {
					var obj map[string]json.RawMessage
					_ = json.Unmarshal([]byte(tc.result), &obj)
					obj["resultType"] = json.RawMessage(`"complete"`)
					raw, _ := json.Marshal(obj)
					result = string(raw)
				}
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":` + result + `}`))
			}))
			defer ts.Close()
			tr, err := mcp.NewStreamableHTTPClientTransport(ts.URL)
			if err != nil {
				t.Fatal(err)
			}
			c := mcp.NewClient(tr)
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			reg, err := c.AsRegistry(ctx)
			if err != nil {
				t.Fatal(err)
			}
			probe, ok := reg.Get("probe")
			if !ok {
				t.Fatal("probe not in registry")
			}
			out, err := probe.ExecuteJSON(ctx, json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			if !json.Valid(out) {
				t.Fatalf("output is not JSON: %s", out)
			}
			if len(out) > 0 && (out[0] == ' ' || out[len(out)-1] == '\n') {
				t.Errorf("output keeps surrounding whitespace: %q", out)
			}
			var got, want any
			_ = json.Unmarshal(out, &got)
			_ = json.Unmarshal([]byte(tc.want), &want)
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("output = %s, want %s", out, tc.want)
			}
		})
	}
}
