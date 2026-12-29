package chunk_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/memory"
	"github.com/YasserCR/galdor/pkg/memory/chunk"
)

func texts(cs []memory.Chunk) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Text)
	}
	return out
}

func TestChunkers_RejectBadParams(t *testing.T) {
	t.Parallel()
	doc := memory.Document{Text: "x"}
	for name, c := range map[string]struct {
		chunker chunk.Chunker
		want    string
	}{
		"recursive size":          {chunk.Recursive{Size: 0}, "Recursive.Size must be > 0"},
		"recursive overlap neg":   {chunk.Recursive{Size: 5, Overlap: -1}, "Recursive.Overlap must be in [0, Size)"},
		"recursive overlap equal": {chunk.Recursive{Size: 5, Overlap: 5}, "Recursive.Overlap must be in [0, Size)"},
		"fixed overlap neg":       {chunk.FixedSize{Size: 5, Overlap: -1}, "FixedSize.Overlap must be in [0, Size)"},
		"sentence size":           {chunk.Sentence{Size: 0}, "Sentence.Size must be > 0"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := c.chunker.Chunk(doc)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if out != nil {
				t.Fatalf("chunks on error: %+v", out)
			}
		})
	}
}

func TestChunkers_EmptyDocument(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]chunk.Chunker{
		"fixed":     chunk.FixedSize{Size: 4},
		"recursive": chunk.Recursive{Size: 4},
	} {
		out, err := c.Chunk(memory.Document{ID: "d"})
		if err != nil || len(out) != 0 {
			t.Errorf("%s: got %+v, %v; want no chunks", name, out, err)
		}
	}
}

func TestRecursive_ShortDocumentIsOneChunk(t *testing.T) {
	t.Parallel()
	doc := memory.Document{ID: "d", Text: "short text", Metadata: map[string]string{"k": "v"}}
	out, err := chunk.Recursive{Size: 50}.Chunk(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("got %d chunks", len(out))
	}
	if c := out[0]; c.Text != doc.Text || c.DocumentID != "d" || c.Index != 0 || c.Metadata["k"] != "v" {
		t.Fatalf("chunk %+v", c)
	}
}

func TestRecursive_OverlapCarriesTail(t *testing.T) {
	t.Parallel()
	out, err := chunk.Recursive{Size: 10, Overlap: 3}.Chunk(memory.Document{Text: "aaaa bbbb cccc dddd"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"aaaa bbbb ", "bb cccc ", "cc dddd"}
	if got := texts(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %q, want %q", got, want)
	}
	for i, c := range out {
		if c.Index != i {
			t.Errorf("chunk %d has Index %d", i, c.Index)
		}
	}
}

// With separators that run out before a piece fits, the piece is split
// at the rune level.
func TestRecursive_CustomSeparatorsFallBackToRunes(t *testing.T) {
	t.Parallel()
	out, err := chunk.Recursive{Size: 5, Separators: []string{" "}}.Chunk(memory.Document{Text: "abcdefghijkl mn"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"abcde", "fghij", "kl mn"}
	if got := texts(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %q, want %q", got, want)
	}
}

func TestRecursive_RuneFallbackKeepsRemainder(t *testing.T) {
	t.Parallel()
	out, err := chunk.Recursive{Size: 4}.Chunk(memory.Document{Text: "ññññññ"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ññññ", "ññ"}
	if got := texts(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %q, want %q", got, want)
	}
}

func TestSentence_LongSentenceAndTrailingFragment(t *testing.T) {
	t.Parallel()
	doc := memory.Document{ID: "d", Text: "Short. This sentence is far longer than ten. End"}
	out, err := chunk.Sentence{Size: 10}.Chunk(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Short.", "This sentence is far longer than ten.", "End"}
	if got := texts(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %q, want %q", got, want)
	}
	for i, c := range out {
		if c.Index != i || c.DocumentID != "d" {
			t.Errorf("chunk %d = %+v", i, c)
		}
	}
}

// A period inside a number is not a sentence boundary.
func TestSentence_PunctuationNeedsFollowingSpace(t *testing.T) {
	t.Parallel()
	out, err := chunk.Sentence{Size: 1}.Chunk(memory.Document{Text: "Pi is 3.14 today. Yes!"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Pi is 3.14 today.", "Yes!"}
	if got := texts(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %q, want %q", got, want)
	}
}

// TestRecursive_ChunksNeverExceedSize checks, over texts of every shape,
// that each chunk is at most Size runes, that each chunk after the first
// starts with up to Overlap runes from the end of the previous one, and
// that dropping that carried text rebuilds the document.
func TestRecursive_ChunksNeverExceedSize(t *testing.T) {
	t.Parallel()
	docs := []string{
		"aaaa bbbbbbbbb cc",
		"aaaa bbbbbbbbbb",
		strings.Repeat("a", 25),
		strings.Repeat("ñ", 31),
		"one two three four five six seven eight nine ten eleven twelve",
		"First paragraph here.\n\nSecond one is a bit longer. It has two sentences!\nThird line? Yes.",
		strings.Repeat("word ", 40) + strings.Repeat("x", 37),
	}
	for _, text := range docs {
		for size := 1; size <= 16; size++ {
			for overlap := 0; overlap < size; overlap++ {
				r := chunk.Recursive{Size: size, Overlap: overlap}
				out, err := r.Chunk(memory.Document{Text: text})
				if err != nil {
					t.Fatalf("%+v: %v", r, err)
				}
				var rebuilt strings.Builder
				for i, c := range out {
					runes := []rune(c.Text)
					if len(runes) > size {
						t.Fatalf("%+v on %q: chunk %d %q has %d runes, more than Size", r, text, i, c.Text, len(runes))
					}
					carried := 0
					if i > 0 {
						carried = sharedOverlap([]rune(out[i-1].Text), runes, overlap)
					}
					rebuilt.WriteString(string(runes[carried:]))
				}
				if rebuilt.String() != text {
					t.Fatalf("%+v on %q: chunks %q do not rebuild the text", r, text, texts(out))
				}
			}
		}
	}
}

// TestRecursive_OverlapKeptForUnbrokenText checks that text with no
// separator to split on still overlaps, within Size.
func TestRecursive_OverlapKeptForUnbrokenText(t *testing.T) {
	t.Parallel()
	out, err := chunk.Recursive{Size: 10, Overlap: 3}.Chunk(memory.Document{Text: strings.Repeat("a", 7) + strings.Repeat("b", 7) + strings.Repeat("c", 7)})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"aaaaaaa", "aaabbbbbbb", "bbbccccccc"}
	if got := texts(out); !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %q, want %q", got, want)
	}
}

// sharedOverlap returns the length of the longest suffix of prev, at most
// max runes, that next starts with. The chunker carries exactly such a
// suffix, so the longest match is the carried text.
func sharedOverlap(prev, next []rune, max int) int {
	for n := min(max, len(prev), len(next)); n > 0; n-- {
		if string(prev[len(prev)-n:]) == string(next[:n]) {
			return n
		}
	}
	return 0
}
