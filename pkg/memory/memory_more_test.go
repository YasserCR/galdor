package memory_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/memory"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestHashingEmbedder_DefaultDimensions(t *testing.T) {
	t.Parallel()
	for name, e := range map[string]memory.HashingEmbedder{
		"constructor": memory.NewHashingEmbedder(0),
		"zero value":  {},
	} {
		if e.Dimensions() != 256 {
			t.Errorf("%s: Dimensions() = %d, want 256", name, e.Dimensions())
		}
		vecs, err := e.Embed(context.Background(), []string{"hello"})
		if err != nil {
			t.Fatal(err)
		}
		if len(vecs[0]) != 256 {
			t.Errorf("%s: vector length %d, want 256", name, len(vecs[0]))
		}
	}
}

func TestHashingEmbedder_TextWithoutTokensIsZeroVector(t *testing.T) {
	t.Parallel()
	e := memory.NewHashingEmbedder(8)
	vecs, err := e.Embed(context.Background(), []string{"", " ,.!? -- "})
	if err != nil {
		t.Fatal(err)
	}
	zero := make([]float32, 8)
	for i, v := range vecs {
		if !reflect.DeepEqual(v, zero) {
			t.Errorf("vector %d = %v, want all zeros", i, v)
		}
	}
}

// Letters with diacritics are part of a token, and case folding
// applies to them too.
func TestHashingEmbedder_DiacriticsStayInTokens(t *testing.T) {
	t.Parallel()
	e := memory.NewHashingEmbedder(64)
	vecs, err := e.Embed(context.Background(), []string{"café", "CAFÉ", "caf"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(vecs[0], vecs[1]) {
		t.Error("café and CAFÉ should embed the same")
	}
	if reflect.DeepEqual(vecs[0], vecs[2]) {
		t.Error("café must not reduce to caf")
	}
}

// Tokens whose signed hashes cancel out give a zero vector, not NaN
// from normalizing by a zero length.
func TestHashingEmbedder_CancellingTokensGiveZeroNotNaN(t *testing.T) {
	t.Parallel()
	e := memory.NewHashingEmbedder(1) // every token lands in the same bucket
	var pos, neg string
	for i := 0; i < 64 && (pos == "" || neg == ""); i++ {
		tok := fmt.Sprintf("tok%d", i)
		v, err := e.Embed(context.Background(), []string{tok})
		if err != nil {
			t.Fatal(err)
		}
		switch v[0][0] {
		case 1:
			pos = tok
		case -1:
			neg = tok
		}
	}
	if pos == "" || neg == "" {
		t.Fatal("no tokens with opposite signs found")
	}
	v, err := e.Embed(context.Background(), []string{pos + " " + neg})
	if err != nil {
		t.Fatal(err)
	}
	if got := v[0][0]; got != 0 || math.IsNaN(float64(got)) {
		t.Fatalf("vector = %v, want [0]", v[0])
	}
}

// ID-less chunks with a negative Index get a fusion key distinct from
// the positive Index, and repeats of the same chunk still fuse.
func TestHybridRetriever_NegativeIndexCompositeKey(t *testing.T) {
	t.Parallel()
	neg := memory.Result{Chunk: memory.Chunk{DocumentID: "doc", Index: -12, Text: "neg"}}
	pos := memory.Result{Chunk: memory.Chunk{DocumentID: "doc", Index: 12, Text: "pos"}}
	h := &memory.HybridRetriever{Sources: []memory.Searcher{
		fixedSearcher{pos, neg},
		fixedSearcher{neg},
	}}
	got, err := h.Retrieve(context.Background(), memory.Query{Text: "q"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d results, want 2: %+v", len(got), got)
	}
	if got[0].Chunk.Text != "neg" || got[1].Chunk.Text != "pos" {
		t.Fatalf("order %q, %q; the chunk both sources return ranks first", got[0].Chunk.Text, got[1].Chunk.Text)
	}
}

type fixedSearcher []memory.Result

func (f fixedSearcher) Retrieve(context.Context, memory.Query) ([]memory.Result, error) {
	return f, nil
}

func TestInMemoryStore_AddAssignsIDs(t *testing.T) {
	t.Parallel()
	s := memory.NewInMemoryStore()
	defer func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	ctx := context.Background()
	if err := s.Add(ctx, []memory.Chunk{{Text: "alpha one"}, {Text: "alpha two"}}); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 2 {
		t.Fatalf("Len = %d, want 2 (ID-less chunks must not overwrite each other)", s.Len())
	}
	res, err := s.Retrieve(ctx, memory.Query{Text: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Chunk.ID == "" || res[1].Chunk.ID == "" || res[0].Chunk.ID == res[1].Chunk.ID {
		t.Fatalf("results %+v, want two distinct assigned IDs", res)
	}
}

func TestInMemoryStore_DeleteRejectsEmptyID(t *testing.T) {
	t.Parallel()
	s := memory.NewInMemoryStore()
	if err := s.Add(context.Background(), []memory.Chunk{{ID: "c", DocumentID: "d", Text: "x"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), ""); err == nil {
		t.Fatal("expected an error for an empty documentID")
	}
	if s.Len() != 1 {
		t.Fatalf("Len = %d, nothing should be deleted", s.Len())
	}
}

func TestInMemoryStore_LexicalQueryWithoutMatches(t *testing.T) {
	t.Parallel()
	s := memory.NewInMemoryStore()
	ctx := context.Background()
	if err := s.Add(ctx, []memory.Chunk{{ID: "a", Text: "quito lima"}, {ID: "empty"}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"bogota", "   "} {
		res, err := s.Retrieve(ctx, memory.Query{Text: q})
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 0 {
			t.Errorf("query %q: got %+v, want no results", q, res)
		}
	}
}

// A zero-length chunk vector has cosine 0 with any query; it is kept,
// since only negative similarity is dropped.
func TestInMemoryStore_ZeroVectorScoresZero(t *testing.T) {
	t.Parallel()
	s := memory.NewInMemoryStore()
	ctx := context.Background()
	if err := s.Add(ctx, []memory.Chunk{
		{ID: "zero", Embedding: []float32{0, 0}},
		{ID: "same", Embedding: []float32{1, 0}},
		{ID: "opposite", Embedding: []float32{-1, 0}},
	}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Retrieve(ctx, memory.Query{Embedding: []float32{1, 0}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || res[0].Chunk.ID != "same" || res[1].Chunk.ID != "zero" || res[1].Score != 0 {
		t.Fatalf("results %+v, want same then zero (score 0)", res)
	}
}

// recordingStore remembers the last query it received.
type recordingStore struct {
	memory.Store
	last memory.Query
}

func (r *recordingStore) Retrieve(_ context.Context, q memory.Query) ([]memory.Result, error) {
	r.last = q
	return nil, nil
}

func TestRetriever_ConfigurationAndErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if _, err := (&memory.Retriever{}).Retrieve(ctx, memory.Query{Text: "q"}); err == nil || !strings.Contains(err.Error(), "Store is nil") {
		t.Fatalf("nil store: err = %v", err)
	}

	sentinel := errors.New("embedder down")
	failing := memory.EmbedderFunc{Dim: 2, Fn: func(context.Context, []string) ([][]float32, error) { return nil, sentinel }}
	rs := &recordingStore{}
	if _, err := (&memory.Retriever{Store: rs, Embedder: failing}).Retrieve(ctx, memory.Query{Text: "q"}); !errors.Is(err, sentinel) {
		t.Fatalf("embedder error: err = %v, want %v", err, sentinel)
	}

	r := &memory.Retriever{Store: rs, DefaultK: 7}
	if _, err := r.Retrieve(ctx, memory.Query{Text: "q"}); err != nil {
		t.Fatal(err)
	}
	if rs.last.K != 7 || rs.last.Text != "q" || rs.last.Embedding != nil {
		t.Fatalf("forwarded query %+v, want K=7 and no embedding", rs.last)
	}
	if _, err := r.Retrieve(ctx, memory.Query{Text: "q", K: 2}); err != nil {
		t.Fatal(err)
	}
	if rs.last.K != 2 {
		t.Fatalf("explicit K overridden: %d", rs.last.K)
	}
}

// Each Snapshot that evicts folds its summary into the running one.
func TestWindow_SummariesAccumulate(t *testing.T) {
	t.Parallel()
	w := &memory.Window{
		MaxMessages: 3,
		Summarizer: memory.SummarizerFunc(func(_ context.Context, ms []schema.Message) (string, error) {
			parts := make([]string, 0, len(ms))
			for _, m := range ms {
				parts = append(parts, m.Text())
			}
			return "[" + strings.Join(parts, ",") + "]", nil
		}),
	}
	ctx := context.Background()
	w.AppendAll([]schema.Message{schema.SystemMessage("sys"), schema.UserMessage("a"), schema.AssistantMessage("b")})
	if _, err := w.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	w.Append(schema.UserMessage("c"))
	out, err := w.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0].Text() != "sys" || out[2].Text() != "c" {
		t.Fatalf("snapshot %+v", out)
	}
	if want := "Conversation summary so far:\n[a]\n\n[b]"; out[1].Name != "summary" || out[1].Text() != want {
		t.Fatalf("summary %q, want %q", out[1].Text(), want)
	}
}

// Messages without text, such as tool-call-only replies, cost no
// tokens against MaxTokens.
func TestWindow_EmptyTextCostsNoTokens(t *testing.T) {
	t.Parallel()
	w := &memory.Window{MaxTokens: 1}
	callOnly := schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "c1", Name: "t"}}}
	w.AppendAll([]schema.Message{callOnly, schema.UserMessage("abcd")})
	out, err := w.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("snapshot has %d messages, want both kept: %+v", len(out), out)
	}
}
