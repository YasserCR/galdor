package graph

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestNewMemoryCheckpointerWithLimit_NegativeMeansUnbounded(t *testing.T) {
	t.Parallel()
	cp := NewMemoryCheckpointerWithLimit[counter](-1)
	for i := 1; i <= 5; i++ {
		if err := cp.Save(context.Background(), Checkpoint[counter]{RunID: "r", Step: i, State: counter{N: i}}); err != nil {
			t.Fatal(err)
		}
	}
	h := cp.History("r")
	if len(h) != 5 {
		t.Fatalf("history len = %d, want 5 (negative limit is unbounded)", len(h))
	}
	for i, ck := range h {
		if ck.Step != i+1 {
			t.Errorf("history[%d].Step = %d, want %d", i, ck.Step, i+1)
		}
	}
}

type ptrState struct {
	Items []string
}

// TestMemoryCheckpointer_DeepCopiesPointerState verifies a pointer state
// is snapshotted, not aliased: mutating the original after Save leaves
// the stored checkpoint intact.
func TestMemoryCheckpointer_DeepCopiesPointerState(t *testing.T) {
	t.Parallel()
	cp := NewMemoryCheckpointer[*ptrState]()
	orig := &ptrState{Items: []string{"a", "b"}}
	if err := cp.Save(context.Background(), Checkpoint[*ptrState]{RunID: "r", State: orig}); err != nil {
		t.Fatal(err)
	}
	orig.Items[0] = "mutated"
	ck, ok, err := cp.Load(context.Background(), "r")
	if err != nil || !ok {
		t.Fatalf("Load = %v, %v", ok, err)
	}
	if ck.State == orig {
		t.Fatal("stored state aliases the caller's pointer")
	}
	if ck.State.Items[0] != "a" {
		t.Errorf("stored Items = %v, want [a b] (snapshot before mutation)", ck.State.Items)
	}
}

type ptrUnexported struct {
	Public string
	hidden int
}

func TestMemoryCheckpointer_RejectsPointerToLossyStruct(t *testing.T) {
	t.Parallel()
	cp := NewMemoryCheckpointer[*ptrUnexported]()
	err := cp.Save(context.Background(), Checkpoint[*ptrUnexported]{RunID: "r", State: &ptrUnexported{Public: "x", hidden: 1}})
	if err == nil || !strings.Contains(err.Error(), "implement graph.Cloner") {
		t.Fatalf("err = %v, want a Cloner hint for a pointer to a struct with unexported fields", err)
	}
	if h := cp.History("r"); h != nil {
		t.Errorf("rejected state was stored: %+v", h)
	}
}

// TestMemoryCheckpointer_DeepCopiesNonStructState covers states that are
// not structs (maps, slices): they are deep-copied through gob.
func TestMemoryCheckpointer_DeepCopiesNonStructState(t *testing.T) {
	t.Parallel()
	cp := NewMemoryCheckpointer[map[string][]int]()
	orig := map[string][]int{"k": {1, 2}}
	if err := cp.Save(context.Background(), Checkpoint[map[string][]int]{RunID: "r", State: orig}); err != nil {
		t.Fatal(err)
	}
	orig["k"][0] = 99
	orig["new"] = nil
	ck, _, err := cp.Load(context.Background(), "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(ck.State) != 1 || ck.State["k"][0] != 1 {
		t.Errorf("stored state = %v, want map[k:[1 2]]", ck.State)
	}
}

// unregisteredValue is stored behind an interface without gob.Register,
// which gob cannot encode.
type unregisteredValue struct{ X int }

func TestMemoryCheckpointer_RejectsUnencodableState(t *testing.T) {
	t.Parallel()
	cp := NewMemoryCheckpointer[map[string]any]()
	err := cp.Save(context.Background(), Checkpoint[map[string]any]{
		RunID: "r", State: map[string]any{"v": unregisteredValue{X: 1}},
	})
	if err == nil {
		t.Fatal("Save accepted a state gob cannot encode")
	}
	if !strings.Contains(err.Error(), "is not gob-serializable") || !strings.Contains(err.Error(), "implement graph.Cloner") {
		t.Errorf("err = %q, want the not-serializable message with a Cloner hint", err)
	}
	if errors.Unwrap(err) == nil {
		t.Error("the underlying gob error should be wrapped")
	}
}

var errUndecodable = errors.New("cannot decode")

// decodeFails encodes fine but refuses to decode, so the gob round-trip
// fails on the decode half.
type decodeFails struct{ X int }

func (decodeFails) GobEncode() ([]byte, error) { return []byte{1}, nil }
func (*decodeFails) GobDecode([]byte) error    { return errUndecodable }

func TestMemoryCheckpointer_SurfacesDecodeFailure(t *testing.T) {
	t.Parallel()
	cp := NewMemoryCheckpointer[decodeFails]()
	err := cp.Save(context.Background(), Checkpoint[decodeFails]{RunID: "r", State: decodeFails{X: 1}})
	if !errors.Is(err, errUndecodable) {
		t.Fatalf("err = %v, want the decode error wrapped", err)
	}
	if !strings.Contains(err.Error(), "graph: checkpoint decode") {
		t.Errorf("err = %q, want the checkpoint-decode context", err)
	}
	if _, ok, _ := cp.Load(context.Background(), "r"); ok {
		t.Error("a state that failed to copy was stored")
	}
}
