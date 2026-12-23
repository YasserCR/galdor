package mcp

import (
	"encoding/json"
	"testing"
)

func TestEncodeHeaderValue(t *testing.T) {
	cases := []struct{ in, want string }{
		{"us-west1", "us-west1"},
		{"Hello, 世界", "=?base64?SGVsbG8sIOS4lueVjA==?="},
		{" padded ", "=?base64?IHBhZGRlZCA=?="},
		{"line1\nline2", "=?base64?bGluZTEKbGluZTI=?="},
		{"=?base64?literal?=", "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?="},
		{"", ""},
		{"tab\tinside", "tab\tinside"},
	}
	for _, c := range cases {
		if got := encodeHeaderValue(c.in); got != c.want {
			t.Errorf("encodeHeaderValue(%q) = %q, want %q", c.in, got, c.want)
		}
		back, err := decodeHeaderValue(c.want)
		if err != nil || back != c.in {
			t.Errorf("decodeHeaderValue(%q) = %q, %v; want %q", c.want, back, err, c.in)
		}
	}
	if _, err := decodeHeaderValue("=?base64?not base64!?="); err == nil {
		t.Error("a malformed Base64 value should not decode")
	}
	if _, err := decodeHeaderValue("caf\xc3\xa9"); err == nil {
		t.Error("a raw non-ASCII value should not decode")
	}
}

func TestParamHeaders(t *testing.T) {
	valid := `{"type":"object","properties":{
		"region":{"type":"string","x-mcp-header":"Region"},
		"opts":{"type":"object","properties":{"dry":{"type":"boolean","x-mcp-header":"Dry-Run"}}},
		"x-mcp-header":{"type":"string"},
		"query":{"type":"string"}}}`
	if got, err := paramHeaders(nil); got != nil || err != nil {
		t.Errorf("paramHeaders(no schema) = %v, %v; want none", got, err)
	}
	got, err := paramHeaders(json.RawMessage(valid))
	if err != nil {
		t.Fatalf("valid schema rejected: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d headers, want 2: %+v", len(got), got)
	}

	invalid := map[string]string{
		"number type":    `{"type":"object","properties":{"n":{"type":"number","x-mcp-header":"N"}}}`,
		"under items":    `{"type":"object","properties":{"l":{"type":"array","items":{"type":"string","x-mcp-header":"L"}}}}`,
		"under oneOf":    `{"type":"object","oneOf":[{"properties":{"a":{"type":"string","x-mcp-header":"A"}}}]}`,
		"duplicate name": `{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"X"},"b":{"type":"string","x-mcp-header":"x"}}}`,
		"empty name":     `{"type":"object","properties":{"a":{"type":"string","x-mcp-header":""}}}`,
		"bad token":      `{"type":"object","properties":{"a":{"type":"string","x-mcp-header":"Bad Name"}}}`,
		"at the root":    `{"type":"object","x-mcp-header":"Root"}`,
		"not JSON":       `{"type":`,
	}
	for name, schema := range invalid {
		if _, err := paramHeaders(json.RawMessage(schema)); err == nil {
			t.Errorf("%s: schema accepted, want rejection", name)
		}
	}
}

func TestParamHeaderValue(t *testing.T) {
	args := json.RawMessage(`{"region":"eu","n":42,"big":9007199254740993,"frac":1.5,"flag":true,"nil":null,"o":{"k":"v"}}`)
	cases := []struct {
		h    paramHeader
		want string
		ok   bool
	}{
		{paramHeader{path: []string{"region"}, typ: "string"}, "eu", true},
		{paramHeader{path: []string{"n"}, typ: "integer"}, "42", true},
		{paramHeader{path: []string{"big"}, typ: "integer"}, "", false},
		{paramHeader{path: []string{"frac"}, typ: "integer"}, "", false},
		{paramHeader{path: []string{"flag"}, typ: "boolean"}, "true", true},
		{paramHeader{path: []string{"nil"}, typ: "string"}, "", false},
		{paramHeader{path: []string{"missing"}, typ: "string"}, "", false},
		{paramHeader{path: []string{"o", "k"}, typ: "string"}, "v", true},
		{paramHeader{path: []string{"region", "k"}, typ: "string"}, "", false},
		{paramHeader{path: []string{"n"}, typ: "string"}, "", false},
		{paramHeader{path: []string{"region"}, typ: "boolean"}, "", false},
		{paramHeader{path: []string{"flag"}, typ: "integer"}, "", false},
		{paramHeader{path: []string{"n"}, typ: "number"}, "", false},
	}
	for _, c := range cases {
		got, ok := c.h.value(args)
		if got != c.want || ok != c.ok {
			t.Errorf("value(%v) = %q, %v; want %q, %v", c.h.path, got, ok, c.want, c.ok)
		}
	}
}

func TestContentPart_EmptyTextKept(t *testing.T) {
	b, err := json.Marshal(ContentPart{Type: "text"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"type":"text","text":""}` {
		t.Errorf("empty text part = %s", b)
	}
	b, _ = json.Marshal(ContentPart{Type: "image", Data: "AA==", MimeType: "image/png"})
	if string(b) != `{"type":"image","data":"AA==","mimeType":"image/png"}` {
		t.Errorf("image part = %s", b)
	}
}
