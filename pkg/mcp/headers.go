package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Header values that cannot travel as plain ASCII are sent as
// =?base64?{value}?=.
const (
	b64Prefix = "=?base64?"
	b64Suffix = "?="
)

// encodeHeaderValue returns v as an HTTP header value: as is when it is
// plain printable ASCII without leading or trailing whitespace, otherwise
// Base64-wrapped. A plain value that looks like the wrapping is wrapped
// too, so it cannot be mistaken for one.
func encodeHeaderValue(v string) string {
	if headerSafe(v) && (!strings.HasPrefix(v, b64Prefix) || !strings.HasSuffix(v, b64Suffix)) {
		return v
	}
	return b64Prefix + base64.StdEncoding.EncodeToString([]byte(v)) + b64Suffix
}

// headerSafe reports whether v can be a header value as is.
func headerSafe(v string) bool {
	if v == "" {
		return true
	}
	if v[0] == ' ' || v[0] == '\t' || v[len(v)-1] == ' ' || v[len(v)-1] == '\t' {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < 0x20 || c > 0x7e) && c != '\t' {
			return false
		}
	}
	return true
}

// decodeHeaderValue reverses encodeHeaderValue.
func decodeHeaderValue(v string) (string, error) {
	if strings.HasPrefix(v, b64Prefix) && strings.HasSuffix(v, b64Suffix) && len(v) >= len(b64Prefix)+len(b64Suffix) {
		b, err := base64.StdEncoding.DecodeString(v[len(b64Prefix) : len(v)-len(b64Suffix)])
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < 0x20 || c > 0x7e) && c != '\t' {
			return "", errors.New("mcp: header value has invalid characters")
		}
	}
	return v, nil
}

// paramHeader is a tool argument mirrored into an Mcp-Param header.
type paramHeader struct {
	name string   // the header is Mcp-Param-{name}
	path []string // property names from the schema root to the argument
	typ  string   // "string", "integer" or "boolean"
}

// maxSafeInteger is the largest integer an Mcp-Param header may carry.
const maxSafeInteger = 1<<53 - 1

// value returns the header value for this argument in args, or false
// when the argument is absent, null or of the wrong type.
func (p paramHeader) value(args json.RawMessage) (string, bool) {
	cur := args
	for _, key := range p.path {
		var obj map[string]json.RawMessage
		if json.Unmarshal(cur, &obj) != nil {
			return "", false
		}
		next, ok := obj[key]
		if !ok {
			return "", false
		}
		cur = next
	}
	if t := bytes.TrimSpace(cur); len(t) == 0 || string(t) == "null" {
		return "", false
	}
	switch p.typ {
	case "string":
		var s string
		if json.Unmarshal(cur, &s) != nil {
			return "", false
		}
		return s, true
	case "boolean":
		var b bool
		if json.Unmarshal(cur, &b) != nil {
			return "", false
		}
		return strconv.FormatBool(b), true
	case "integer":
		dec := json.NewDecoder(bytes.NewReader(cur))
		dec.UseNumber()
		var n json.Number
		if dec.Decode(&n) != nil {
			return "", false
		}
		f, err := n.Float64()
		if err != nil || f != float64(int64(f)) || f > maxSafeInteger || f < -maxSafeInteger {
			return "", false
		}
		return strconv.FormatInt(int64(f), 10), true
	}
	return "", false
}

// paramHeaders returns the x-mcp-header annotations of a tool's input
// schema, or an error when any of them is invalid: an empty or
// non-token name, a name used twice (ignoring case), a property that is
// not a string, integer or boolean, or an annotation that is not reached
// from the root through properties alone.
func paramHeaders(schema json.RawMessage) ([]paramHeader, error) {
	if len(schema) == 0 {
		return nil, nil
	}
	var root any
	if err := json.Unmarshal(schema, &root); err != nil {
		return nil, fmt.Errorf("input schema is not JSON: %w", err)
	}
	var out []paramHeader
	seen := map[string]bool{}
	// propsMap is true for the value of a properties keyword: its keys
	// are property names, not schema keywords.
	var walk func(node any, path []string, propsMap bool) error
	walk = func(node any, path []string, propsMap bool) error {
		switch n := node.(type) {
		case map[string]any:
			if raw, ok := n["x-mcp-header"]; ok && !propsMap {
				props, ok := propertyPath(path)
				if !ok {
					return fmt.Errorf("x-mcp-header at %s is not reached through properties alone", strings.Join(path, "/"))
				}
				name, _ := raw.(string)
				if !isToken(name) {
					return fmt.Errorf("x-mcp-header %q is not a valid header name", name)
				}
				if seen[strings.ToLower(name)] {
					return fmt.Errorf("x-mcp-header %q is used twice", name)
				}
				seen[strings.ToLower(name)] = true
				typ, _ := n["type"].(string)
				if typ != "string" && typ != "integer" && typ != "boolean" {
					return fmt.Errorf("x-mcp-header %q is on a property of type %v", name, n["type"])
				}
				out = append(out, paramHeader{name: name, path: props, typ: typ})
			}
			for k, v := range n {
				if err := walk(v, append(path[:len(path):len(path)], k), k == "properties" && !propsMap); err != nil {
					return err
				}
			}
		case []any:
			for i, v := range n {
				if err := walk(v, append(path[:len(path):len(path)], strconv.Itoa(i)), false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root, nil, false); err != nil {
		return nil, err
	}
	return out, nil
}

// propertyPath returns the property names of a schema path made only of
// properties/{name} steps.
func propertyPath(path []string) ([]string, bool) {
	if len(path) == 0 || len(path)%2 != 0 {
		return nil, false
	}
	props := make([]string, 0, len(path)/2)
	for i := 0; i < len(path); i += 2 {
		if path[i] != "properties" {
			return nil, false
		}
		props = append(props, path[i+1])
	}
	return props, true
}

// isToken reports whether s is an HTTP field-name token (RFC 9110).
func isToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}
