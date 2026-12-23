package jsonschema

import (
	"reflect"
	"strings"
	"testing"
)

func TestFromRaw(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "{}"} {
		s, err := FromRaw([]byte(raw))
		if err != nil || s == nil || !reflect.DeepEqual(*s, Schema{}) {
			t.Errorf("FromRaw(%q) = %+v, %v; want an empty schema", raw, s, err)
		}
	}

	s, err := FromRaw([]byte(`{"type":"object","properties":{"q":{"type":"string","description":"query"}},"required":["q"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Type != "object" || s.Properties["q"].Type != "string" || s.Properties["q"].Description != "query" {
		t.Fatalf("decoded %+v", s)
	}
	if !reflect.DeepEqual(s.Required, []string{"q"}) {
		t.Fatalf("required %v", s.Required)
	}

	if s, err := FromRaw([]byte(`{"type":`)); err == nil || s != nil {
		t.Fatalf("invalid JSON: got %+v, %v; want an error", s, err)
	}
}

func TestFor_UnsupportedNestedTypesPropagateErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]func() (*Schema, error){
		"slice of chan":    func() (*Schema, error) { return For[[]chan int]() },
		"map of func":      func() (*Schema, error) { return For[map[string]func()]() },
		"struct with chan": func() (*Schema, error) { return For[struct{ C chan int }]() },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := fn()
			if err == nil || !strings.Contains(err.Error(), "unsupported type") || s != nil {
				t.Fatalf("got %+v, %v; want an unsupported type error", s, err)
			}
		})
	}
}

func TestFor_InterfaceFieldIsUnconstrained(t *testing.T) {
	t.Parallel()
	type in struct {
		Value any   `json:"value"`
		List  []any `json:"list"`
	}
	s, err := For[in]()
	if err != nil {
		t.Fatal(err)
	}
	if got := marshal(t, s.Properties["value"]); got != "{}" {
		t.Errorf("value = %s, want {}", got)
	}
	if got := marshal(t, s.Properties["list"]); got != `{"type":"array","items":{}}` {
		t.Errorf("list = %s", got)
	}
}

func TestFor_EmptyAndAllOptionalStructs(t *testing.T) {
	t.Parallel()
	empty, err := For[struct{}]()
	if err != nil {
		t.Fatal(err)
	}
	if got := marshal(t, empty); got != `{"type":"object","additionalProperties":false}` {
		t.Errorf("empty struct = %s", got)
	}

	type optional struct {
		A string `json:"a,omitempty"`
		B *int   `json:"b"`
	}
	s, err := For[optional]()
	if err != nil {
		t.Fatal(err)
	}
	if s.Required != nil {
		t.Errorf("required = %#v, want nil", s.Required)
	}
	if len(s.Properties) != 2 {
		t.Errorf("properties = %v", s.Properties)
	}
}

func TestFor_FieldNamesWithoutJSONName(t *testing.T) {
	t.Parallel()
	type in struct {
		Plain    string
		Optional string `json:",omitempty"`
	}
	s, err := For[in]()
	if err != nil {
		t.Fatal(err)
	}
	if s.Properties["Plain"] == nil || s.Properties["Optional"] == nil {
		t.Fatalf("properties %v, want Go field names", s.Properties)
	}
	if !reflect.DeepEqual(s.Required, []string{"Plain"}) {
		t.Fatalf("required %v, want [Plain]", s.Required)
	}
}

func TestFor_SchemaTagSkipsEmptySegments(t *testing.T) {
	t.Parallel()
	type in struct {
		N int `json:"n" jsonschema:" , Count of items ,, format=int32 "`
	}
	s, err := For[in]()
	if err != nil {
		t.Fatal(err)
	}
	n := s.Properties["n"]
	if n.Description != "Count of items" || n.Format != "int32" || n.Type != "integer" {
		t.Fatalf("n = %+v", n)
	}
}
