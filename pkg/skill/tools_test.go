package skill_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/skill"
	"github.com/YasserCR/galdor/pkg/tool"
)

// loadSet scans root and fails the test on error.
func loadSet(t *testing.T, root string) *skill.Set {
	t.Helper()
	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestActivate_NoResources(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "notes", "SKILL.md"), skillDoc("notes", "d")+"\n  Write it down.  \n\n")
	write(t, filepath.Join(root, "notes", ".env"), "SECRET=1")
	write(t, filepath.Join(root, "notes", "node_modules", "dep", "index.js"), "x")

	got, err := loadSet(t, root).Activate("notes")
	if err != nil {
		t.Fatal(err)
	}
	want := "<skill_content name=\"notes\">\nWrite it down.\n</skill_content>"
	if got != want {
		t.Fatalf("Activate =\n%s\nwant\n%s", got, want)
	}
}

func TestActivate_ResourceListLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "many")
	write(t, filepath.Join(dir, "SKILL.md"), skillDoc("many", "d"))
	for i := range 201 {
		write(t, filepath.Join(dir, "files", fmt.Sprintf("f%03d.txt", i)), "x")
	}

	got, err := loadSet(t, root).Activate("many")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(got, "<file>"); n != 200 {
		t.Errorf("listed %d files, want 200", n)
	}
	if !strings.Contains(got, "<file>files/f199.txt</file>\n<!-- more files not listed -->\n</skill_resources>") {
		t.Errorf("Activate output does not end the list with the truncation marker:\n%s", got[len(got)-200:])
	}
	if strings.Contains(got, "f200.txt") {
		t.Error("the file past the limit was listed")
	}
}

func TestReadFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "docs")
	write(t, filepath.Join(dir, "SKILL.md"), skillDoc("docs", "d"))
	write(t, filepath.Join(dir, "references", "guide.md"), "the guide")
	write(t, filepath.Join(dir, "at-limit.txt"), strings.Repeat("a", skill.MaxReadBytes))
	write(t, filepath.Join(dir, "too-big.txt"), strings.Repeat("a", skill.MaxReadBytes+1))
	set := loadSet(t, root)

	for _, rel := range []string{"references/guide.md", `references\guide.md`, " references/guide.md ", "./references/../references/guide.md"} {
		got, err := set.ReadFile("docs", rel)
		if err != nil || got != "the guide" {
			t.Errorf("ReadFile(%q) = %q, %v; want the guide", rel, got, err)
		}
	}

	got, err := set.ReadFile("docs", "at-limit.txt")
	if err != nil || len(got) != skill.MaxReadBytes {
		t.Errorf("a file of exactly MaxReadBytes: len %d, err %v", len(got), err)
	}

	_, err = set.ReadFile("docs", "too-big.txt")
	want := fmt.Sprintf(`skill: "too-big.txt" in skill "docs" is %d bytes; the limit is %d`, skill.MaxReadBytes+1, skill.MaxReadBytes)
	if err == nil || err.Error() != want {
		t.Errorf("too big: err = %v, want %q", err, want)
	}

	if _, err := set.ReadFile("nope", "references/guide.md"); !errors.Is(err, skill.ErrNotFound) {
		t.Errorf("unknown skill: err = %v, want ErrNotFound", err)
	}

	for _, tc := range []struct{ rel, want string }{
		{"..", `skill: ".." is not a path inside skill "docs"`},
		{".", `skill: "." is not a path inside skill "docs"`},
		{"   ", `skill: "   " is not a path inside skill "docs"`},
		{"missing.md", `skill: "missing.md" does not exist in skill "docs"`},
		{"references", `skill: "references" in skill "docs" is not a file`},
	} {
		if _, err := set.ReadFile("docs", tc.rel); err == nil || err.Error() != tc.want {
			t.Errorf("ReadFile(%q): err = %v, want %q", tc.rel, err, tc.want)
		}
	}
}

func TestReadFile_SkillDirectoryGone(t *testing.T) {
	t.Parallel()
	gone := filepath.Join(t.TempDir(), "gone")
	set, err := skill.NewSet(&skill.Skill{Name: "gone", Description: "d", Dir: gone})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.ReadFile("gone", "file.md"); err == nil || !strings.HasPrefix(err.Error(), "skill: ") {
		t.Fatalf("err = %v, want an error opening the skill directory", err)
	}
}

func TestTools_Metadata(t *testing.T) {
	t.Parallel()
	set, err := skill.NewSet(&skill.Skill{Name: "b", Description: "d"}, &skill.Skill{Name: "a", Description: "d"})
	if err != nil {
		t.Fatal(err)
	}
	tools := set.Tools()
	if len(tools) != 2 || tools[0].Name() != skill.ActivateToolName || tools[1].Name() != skill.ReadToolName {
		t.Fatalf("Tools = %v", tools)
	}
	for _, tl := range tools {
		if tl.Description() == "" {
			t.Errorf("%s has no description", tl.Name())
		}
	}
	activate, err := json.Marshal(tools[0].Schema())
	if err != nil {
		t.Fatal(err)
	}
	read, err := json.Marshal(tools[1].Schema())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"enum":["a","b"]`, `"required":["name"]`, `"additionalProperties":false`} {
		if !strings.Contains(string(activate), want) {
			t.Errorf("activate schema missing %s: %s", want, activate)
		}
	}
	for _, want := range []string{`"enum":["a","b"]`, `"path":{`, `"required":["name","path"]`, `"additionalProperties":false`} {
		if !strings.Contains(string(read), want) {
			t.Errorf("read schema missing %s: %s", want, read)
		}
	}
}

func TestTools_ExecuteJSON(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "docs", "SKILL.md"), skillDoc("docs", "d")+"Body.\n")
	write(t, filepath.Join(root, "docs", "ref.md"), "reference")
	tools := loadSet(t, root).Tools()
	activate, read := tools[0], tools[1]
	ctx := context.Background()

	out, err := read.ExecuteJSON(ctx, json.RawMessage(`{"name":"docs","path":"ref.md"}`))
	if err != nil || string(out) != `"reference"` {
		t.Errorf("read = %s, %v; want the file as a JSON string", out, err)
	}
	if _, err := read.ExecuteJSON(ctx, json.RawMessage(`{"name":"docs","path":"nope.md"}`)); err == nil || errors.Is(err, tool.ErrInvalidInput) {
		t.Errorf("read of a missing file: err = %v, want a non-input error", err)
	}

	for _, tc := range []struct {
		name string
		tl   tool.AnyTool
		raw  string
	}{
		{"activate wrong type", activate, `{"name":1}`},
		{"activate not JSON", activate, `{`},
		{"read wrong type", read, `{"name":"docs","path":2}`},
		{"read not JSON", read, `[`},
	} {
		if _, err := tc.tl.ExecuteJSON(ctx, json.RawMessage(tc.raw)); !errors.Is(err, tool.ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", tc.name, err)
		}
	}
}
