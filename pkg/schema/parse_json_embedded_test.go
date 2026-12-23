package schema

import (
	"errors"
	"reflect"
	"testing"
)

// Prose-wrapped payloads: the earliest '{' or '[' decides whether an
// object or an array is extracted.
func TestParseJSON_EmbeddedPayloadKind(t *testing.T) {
	t.Parallel()

	arr, err := ParseJSON[[]int]("The ids are [1, 2, 3], as requested.")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(arr, []int{1, 2, 3}) {
		t.Fatalf("array = %v", arr)
	}

	obj, err := ParseJSON[map[string][]int](`Result: {"ids":[4,5]} done.`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(obj, map[string][]int{"ids": {4, 5}}) {
		t.Fatalf("object = %v", obj)
	}

	list, err := ParseJSON[[]sampleShape](`Here: [{"name":"a","count":1}] end`)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "a" || list[0].Count != 1 {
		t.Fatalf("array of objects = %+v", list)
	}
}

func TestParseJSON_BlankInputHasNoPayload(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "   \n\t"} {
		_, err := ParseJSON[sampleShape](raw)
		var bad *BadOutputError
		if !errors.As(err, &bad) || bad.Reason != "no JSON payload found" {
			t.Errorf("ParseJSON(%q) err = %v, want no JSON payload found", raw, err)
		}
	}
}

func TestBadOutputError_WithoutReason(t *testing.T) {
	t.Parallel()
	err := &BadOutputError{Provider: "openai"}
	if got := err.Error(); got != "openai: bad output" {
		t.Errorf("Error() = %q", got)
	}
}
