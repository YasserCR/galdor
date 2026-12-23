package spellbook_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/spellbook"
)

func TestMemBook_GetLatestList(t *testing.T) {
	t.Parallel()
	b := spellbook.New(
		spellbook.Spell{Name: "greet", Version: "v1", Template: "Hi {{.Name}}"},
		spellbook.Spell{Name: "greet", Version: "v2", Template: "Hello {{.Name}}"},
		spellbook.Spell{Name: "bye", Version: "v1", Template: "Bye"},
	)

	got, err := b.Get("greet", "v1")
	if err != nil || got.Template != "Hi {{.Name}}" {
		t.Fatalf("Get = %+v, %v", got, err)
	}

	latest, err := b.Latest("greet")
	if err != nil || latest.Version != "v2" {
		t.Fatalf("Latest = %+v, %v", latest, err)
	}

	all, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Name != "bye" || all[1].Name != "greet" {
		t.Fatalf("List not sorted by name/version: %+v", all)
	}
}

func TestMemBook_NotFound(t *testing.T) {
	t.Parallel()
	b := spellbook.New()
	if _, err := b.Get("nope", "v1"); !errors.Is(err, spellbook.ErrNotFound) {
		t.Errorf("Get missing should be ErrNotFound, got %v", err)
	}
	if _, err := b.Latest("nope"); !errors.Is(err, spellbook.ErrNotFound) {
		t.Errorf("Latest missing should be ErrNotFound, got %v", err)
	}
}

func TestSpell_Render(t *testing.T) {
	t.Parallel()
	s := spellbook.Spell{Name: "t", Template: "Summarize {{.Topic}} in {{.N}} points."}
	out, err := s.Render(map[string]any{"Topic": "Go", "N": 3})
	if err != nil {
		t.Fatal(err)
	}
	if out != "Summarize Go in 3 points." {
		t.Errorf("render = %q", out)
	}
	// A missing key is an error (missingkey=error), so a typo'd template
	// fails loudly instead of rendering "<no value>".
	if _, err := s.Render(map[string]any{"Topic": "Go"}); err == nil {
		t.Error("missing key should error")
	}
}

func TestFileBook_RoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSpell(t, dir, "summarize", "v1", "Summarize:\n{{.Input}}")
	writeSpell(t, dir, "summarize", "2024-06-01", "Summarize concisely:\n{{.Input}}")
	writeSpell(t, dir, "translate", "v1", "Translate to {{.Lang}}")

	b, err := spellbook.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := b.Get("summarize", "v1")
	if err != nil || !strings.HasPrefix(got.Template, "Summarize:") {
		t.Fatalf("Get = %+v, %v", got, err)
	}

	// Lexically greatest: "v1" > "2024-06-01".
	latest, err := b.Latest("summarize")
	if err != nil || latest.Version != "v1" {
		t.Fatalf("Latest = %+v, %v", latest, err)
	}

	all, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("List len = %d, want 3", len(all))
	}
}

func TestFileBook_NotFound(t *testing.T) {
	t.Parallel()
	b, err := spellbook.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get("ghost", "v1"); !errors.Is(err, spellbook.ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestOpen_RejectsNonDir(t *testing.T) {
	t.Parallel()
	f := filepath.Join(t.TempDir(), "afile")
	_ = os.WriteFile(f, []byte("x"), 0o600)
	if _, err := spellbook.Open(f); err == nil {
		t.Error("Open on a file should error")
	}
}

func TestFileBook_RejectsPathTraversal(t *testing.T) {
	t.Parallel()
	b, _ := spellbook.Open(t.TempDir())
	for _, bad := range []string{"../etc", "a/b", "..", "", "x\x00y"} {
		if _, err := b.Get(bad, "v1"); err == nil {
			t.Errorf("Get(%q) should reject traversal", bad)
		}
		if _, err := b.Get("ok", bad); err == nil {
			t.Errorf("Get version %q should reject traversal", bad)
		}
	}
}

func writeSpell(t *testing.T, dir, name, version, content string) {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, version+".md"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNew_LaterDuplicateReplacesEarlier(t *testing.T) {
	t.Parallel()
	b := spellbook.New(
		spellbook.Spell{Name: "greet", Version: "v1", Template: "old"},
		spellbook.Spell{Name: "greet", Version: "v1", Template: "new"},
	)
	got, err := b.Get("greet", "v1")
	if err != nil || got.Template != "new" {
		t.Fatalf("Get = %+v, %v; want the later spell", got, err)
	}
	all, err := b.List()
	if err != nil || len(all) != 1 {
		t.Fatalf("List = %+v, %v; want one spell", all, err)
	}
}

func TestSpell_RenderErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		template string
		data     any
		wantMsg  string
	}{
		{name: "parse", template: "Hi {{.Name", data: map[string]any{"Name": "x"}, wantMsg: `spellbook: parse "bad"`},
		{name: "execute", template: "Hi {{.Missing}}", data: map[string]any{}, wantMsg: `spellbook: render "bad"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := spellbook.Spell{Name: "bad", Template: tt.template}
			out, err := s.Render(tt.data)
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantMsg) {
				t.Fatalf("Render err = %v, want prefix %q", err, tt.wantMsg)
			}
			if out != "" {
				t.Errorf("Render output = %q, want empty on error", out)
			}
		})
	}
}

func TestSpell_RenderVerbatim(t *testing.T) {
	t.Parallel()
	s := spellbook.Spell{Name: "plain", Template: "No actions here."}
	out, err := s.Render(nil)
	if err != nil || out != "No actions here." {
		t.Fatalf("Render = %q, %v; want the text verbatim", out, err)
	}
}

func TestOpen_MissingDir(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	_, err := spellbook.Open(missing)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open(missing) err = %v, want fs.ErrNotExist", err)
	}
}

func TestFileBook_GetReadError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A directory where the version file should be cannot be read as a
	// template, and that is a read failure, not "not found".
	if err := os.MkdirAll(filepath.Join(dir, "greet", "v1.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := spellbook.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.Get("greet", "v1")
	if err == nil {
		t.Fatal("Get on a directory should error")
	}
	if errors.Is(err, spellbook.ErrNotFound) {
		t.Errorf("err = %v, should not be ErrNotFound", err)
	}
	if !strings.HasPrefix(err.Error(), `spellbook: read "greet"@"v1"`) {
		t.Errorf("err = %v, want a read error naming the spell", err)
	}
}

func TestFileBook_Latest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSpell(t, dir, "greet", "v1", "one")
	writeSpell(t, dir, "greet", "v2", "two")
	// Non-.md files and subdirectories are not versions.
	writeFile(t, filepath.Join(dir, "greet", "v9.txt"), "ignored")
	if err := os.MkdirAll(filepath.Join(dir, "greet", "v99.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A spell directory with no version files.
	writeFile(t, filepath.Join(dir, "empty", "notes.txt"), "ignored")

	b, err := spellbook.Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := b.Latest("greet")
	if err != nil || got.Version != "v2" || got.Template != "two" {
		t.Fatalf("Latest(greet) = %+v, %v; want v2", got, err)
	}
	for _, name := range []string{"empty", "ghost"} {
		if _, err := b.Latest(name); !errors.Is(err, spellbook.ErrNotFound) {
			t.Errorf("Latest(%q) err = %v, want ErrNotFound", name, err)
		}
	}
	for _, bad := range []string{"..", "a/b", ""} {
		_, err := b.Latest(bad)
		if err == nil || errors.Is(err, spellbook.ErrNotFound) {
			t.Errorf("Latest(%q) err = %v, want an invalid-name error", bad, err)
		}
	}
}

func TestFileBook_ListSkipsFilesAndNonVersions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeSpell(t, dir, "b", "v1", "b1")
	writeSpell(t, dir, "a", "v2", "a2")
	writeSpell(t, dir, "a", "v1", "a1")
	writeFile(t, filepath.Join(dir, "README.md"), "not a spell")
	writeFile(t, filepath.Join(dir, "a", "notes.txt"), "not a version")

	b, err := spellbook.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	all, err := b.List()
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(all))
	for _, s := range all {
		got = append(got, s.Name+"@"+s.Version+"="+s.Template)
	}
	want := []string{"a@v1=a1", "a@v2=a2", "b@v1=b1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("List = %v, want %v", got, want)
	}
}

func TestFileBook_ListErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantMsg string
	}{
		{
			name: "invalid spell directory name",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				writeSpell(t, dir, "a..b", "v1", "x")
			},
			wantMsg: `invalid name/version "a..b"`,
		},
		{
			name: "invalid version file name",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				writeSpell(t, dir, "ok", "v..1", "x")
			},
			wantMsg: `invalid name/version "v..1"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tt.setup(t, dir)
			b, err := spellbook.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			all, err := b.List()
			if err == nil || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("List = %+v, %v; want error containing %q", all, err, tt.wantMsg)
			}
		})
	}
}

func TestFileBook_ListRootRemoved(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := spellbook.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rmErr := os.Remove(dir); rmErr != nil {
		t.Fatal(rmErr)
	}
	_, err = b.List()
	if !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "spellbook: list ") {
		t.Fatalf("List err = %v, want a wrapped not-exist error", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFileBook_LatestOnPlainFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		// Windows reports listing a file as a directory as "path not
		// found", which reads as a missing spell rather than a list error.
		t.Skip("listing a file as a directory reports not-exist on Windows")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "README.md"), "not a spell")
	b, err := spellbook.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A plain file where a spell directory should be is a store read
	// failure, reported as such rather than as a missing spell.
	_, err = b.Latest("README.md")
	if err == nil || errors.Is(err, spellbook.ErrNotFound) {
		t.Fatalf("Latest err = %v, want a list error", err)
	}
	if !strings.HasPrefix(err.Error(), `spellbook: list "README.md"`) {
		t.Errorf("err = %v, want it to name the spell", err)
	}
}
