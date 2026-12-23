package bm25

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/memory"
)

// pipeTokenizer splits on '|' only, so spaces stay inside terms.
type pipeTokenizer struct{}

func (pipeTokenizer) Tokenize(text string) []string { return strings.Split(text, "|") }

func TestWithTokenizer(t *testing.T) {
	ctx := context.Background()
	s := New(WithTokenizer(pipeTokenizer{}))
	mustAdd(t, s, chunk("a", "foo bar|baz", nil))

	if res, err := s.Retrieve(ctx, memory.Query{Text: "baz"}); err != nil || topID(t, res) != "a" {
		t.Fatalf("baz: %v, %v", res, err)
	}
	// With the custom tokenizer "foo" is not a term of the document.
	if res, err := s.Retrieve(ctx, memory.Query{Text: "foo"}); err != nil || len(res) != 0 {
		t.Fatalf("foo: %v, %v; want no match", res, err)
	}
	if res, err := s.Retrieve(ctx, memory.Query{Text: "foo bar"}); err != nil || topID(t, res) != "a" {
		t.Fatalf("foo bar: %v, %v", res, err)
	}

	// A nil tokenizer keeps the default.
	d := New(WithTokenizer(nil))
	mustAdd(t, d, chunk("a", "foo bar|baz", nil))
	if res, err := d.Retrieve(ctx, memory.Query{Text: "foo"}); err != nil || topID(t, res) != "a" {
		t.Fatalf("default tokenizer: %v, %v", res, err)
	}
}

func scores(t *testing.T, s *Store, q string) map[string]float32 {
	t.Helper()
	res, err := s.Retrieve(context.Background(), memory.Query{Text: q})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float32{}
	for _, r := range res {
		out[r.Chunk.ID] = r.Score
	}
	return out
}

func TestWithParams(t *testing.T) {
	docs := []memory.Chunk{
		chunk("short", "apple", nil),
		chunk("long", "apple pear plum kiwi", nil),
		chunk("twice", "apple apple pear plum", nil),
	}

	def := New()
	mustAdd(t, def, docs...)
	got := scores(t, def, "apple")
	if got["short"] <= got["long"] {
		t.Fatalf("default b should favor the shorter document: %v", got)
	}

	// b = 0 turns off length normalization.
	noLen := New(WithParams(defaultK1, 0))
	mustAdd(t, noLen, docs...)
	got = scores(t, noLen, "apple")
	if got["short"] != got["long"] || got["twice"] <= got["long"] {
		t.Fatalf("b=0: %v, want short == long < twice", got)
	}

	// k1 = 0 saturates term frequency at once: only presence counts.
	noTF := New(WithParams(0, 0))
	mustAdd(t, noTF, docs...)
	got = scores(t, noTF, "apple")
	if got["twice"] != got["long"] || got["short"] != got["long"] {
		t.Fatalf("k1=0: %v, want equal scores", got)
	}
}

func TestStore_AssignsMissingIDs(t *testing.T) {
	ctx := context.Background()
	s := New()
	mustAdd(t, s, memory.Chunk{DocumentID: "d", Text: "alpha"}, memory.Chunk{DocumentID: "d", Text: "alpha beta"})
	if n, _ := s.Len(ctx); n != 2 {
		t.Fatalf("Len = %d, want 2", n)
	}
	res, err := s.Retrieve(ctx, memory.Query{Text: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Chunk.ID == "" || res[0].Chunk.ID == res[1].Chunk.ID {
		t.Fatalf("results %v, want two distinct assigned IDs", ids(res))
	}
}

func TestStore_QueryWithoutTerms(t *testing.T) {
	s := New()
	mustAdd(t, s, chunk("a", "alpha", nil))
	res, err := s.Retrieve(context.Background(), memory.Query{Text: "?! -- ..."})
	if err != nil || res != nil {
		t.Fatalf("res=%v err=%v, want nil,nil", res, err)
	}
}

func TestStore_DeleteEmptyIDAndClose(t *testing.T) {
	ctx := context.Background()
	s := New()
	mustAdd(t, s, chunk("a", "alpha", nil))
	if err := s.Delete(ctx, ""); err == nil {
		t.Fatal("Delete(\"\") should error")
	}
	if n, _ := s.Len(ctx); n != 1 {
		t.Fatalf("Len = %d, nothing should be deleted", n)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestStore_EmbeddingNotAliased(t *testing.T) {
	ctx := context.Background()
	s := New()
	emb := []float32{1, 2}
	c := chunk("a", "alpha", nil)
	c.Embedding = emb
	mustAdd(t, s, c)
	emb[0] = 99

	res, err := s.Retrieve(ctx, memory.Query{Text: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res[0].Chunk.Embedding; !reflect.DeepEqual(got, []float32{1, 2}) {
		t.Fatalf("stored embedding %v changed with the caller's slice", got)
	}
	res[0].Chunk.Embedding[1] = 42
	res, _ = s.Retrieve(ctx, memory.Query{Text: "alpha"})
	if got := res[0].Chunk.Embedding; !reflect.DeepEqual(got, []float32{1, 2}) {
		t.Fatalf("stored embedding %v changed through a result", got)
	}
}

func TestCodeTokenizer_SingleRuneParts(t *testing.T) {
	want := []string{"x_y", "x", "y", "a"}
	if got := Tokenize("x_y a"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Tokenize = %v, want %v", got, want)
	}
}
