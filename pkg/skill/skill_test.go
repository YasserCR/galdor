package skill_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/skill"
	"github.com/YasserCR/galdor/pkg/tool"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const pdfSkill = `---
name: pdf-processing
description: >
  Extract text and tables from PDF files.
  Use when the user mentions PDFs.
license: Apache-2.0
compatibility: "Requires pdftotext"
metadata:
  author: example-org
  version: "1.0"
allowed-tools: Bash(pdftotext:*) Read
---

# PDF processing

Run scripts/extract.sh, then read references/REFERENCE.md if tables fail.
`

func TestParse_Fields(t *testing.T) {
	s, err := skill.Parse([]byte(pdfSkill), "/x/pdf-processing")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "pdf-processing" || s.License != "Apache-2.0" || s.Compatibility != "Requires pdftotext" {
		t.Fatalf("scalars: %+v", s)
	}
	if s.Description != "Extract text and tables from PDF files. Use when the user mentions PDFs." {
		t.Fatalf("folded description: %q", s.Description)
	}
	if s.Metadata["author"] != "example-org" || s.Metadata["version"] != "1.0" {
		t.Fatalf("metadata: %v", s.Metadata)
	}
	if strings.Join(s.AllowedTools, "|") != "Bash(pdftotext:*)|Read" {
		t.Fatalf("allowed-tools: %v", s.AllowedTools)
	}
	if !strings.HasPrefix(s.Body, "# PDF processing") {
		t.Fatalf("body: %q", s.Body)
	}
}

func TestParse_YAMLForms(t *testing.T) {
	cases := []struct {
		name, front, want string
	}{
		{"plain with colon", "description: Use when: the user asks", "Use when: the user asks"},
		{"plain comment", "description: Does things # not this", "Does things"},
		{"plain continuation", "description: first line\n  second line", "first line second line"},
		{"double quoted escapes", `description: "a \"quoted\" \u00e9 \n b"`, "a \"quoted\" é \n b"},
		{"single quoted", `description: 'it''s here'`, "it's here"},
		{"quoted over lines", "description: \"one\n  two\"", "one two"},
		{"literal block", "description: |\n  line one\n  line two\n", "line one\nline two"},
		{"folded paragraphs", "description: >\n  one\n  two\n\n  three\n", "one two\nthree"},
		{"strip chomp", "description: |-\n  x\n", "x"},
		{"crlf", "description: windows\r\nlicense: MIT", "windows"},
		{"comment lines", "# a comment\ndescription: ok\n# another", "ok"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := "---\nname: n\n" + c.front + "\n---\nbody"
			s, err := skill.Parse([]byte(doc), "")
			if err != nil {
				t.Fatal(err)
			}
			if s.Description != c.want {
				t.Fatalf("got %q, want %q", s.Description, c.want)
			}
		})
	}
}

func TestParse_Collections(t *testing.T) {
	doc := "---\nname: n\ndescription: d\nallowed-tools:\n  - Read\n  - Bash(git:*)\nmetadata: {team: core, tier: 'gold'}\nx-owner: me\n---\n"
	s, err := skill.Parse([]byte(doc), "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(s.AllowedTools, " ") != "Read Bash(git:*)" {
		t.Fatalf("allowed-tools list: %v", s.AllowedTools)
	}
	if s.Metadata["team"] != "core" || s.Metadata["tier"] != "gold" {
		t.Fatalf("flow metadata: %v", s.Metadata)
	}
	if s.Extra["x-owner"] != "me" {
		t.Fatalf("extra: %v", s.Extra)
	}
}

func TestParse_Errors(t *testing.T) {
	cases := map[string]string{
		"no frontmatter":   "# just markdown",
		"unclosed":         "---\nname: n\ndescription: d\n",
		"no description":   "---\nname: n\n---\n",
		"duplicate key":    "---\nname: n\nname: m\ndescription: d\n---\n",
		"bad indentation":  "---\nname: n\n  description: d\n---\n",
		"unterminated":     "---\nname: n\ndescription: \"open\n---\n",
		"nested map":       "---\nname: n\ndescription: d\nmetadata:\n  a:\n    b: c\n---\n",
		"anchor":           "---\nname: n\ndescription: &a d\n---\n",
		"description list": "---\nname: n\ndescription:\n  - a\n---\n",
		"not a mapping":    "---\njust text\n---\n",
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := skill.Parse([]byte(doc), ""); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestValidate(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "pdf-processing")
	write(t, filepath.Join(good, "SKILL.md"), pdfSkill)
	if errs := skill.Validate(good); errs != nil {
		t.Fatalf("valid skill reported %v", errs)
	}

	bad := filepath.Join(root, "other")
	write(t, filepath.Join(bad, "SKILL.md"), "---\nname: Bad--Name-\ndescription: "+strings.Repeat("x", 1025)+"\nversion: 2\n---\n")
	errs := skill.Validate(bad)
	all := make([]string, 0, len(errs))
	for _, e := range errs {
		all = append(all, e.Error())
	}
	joined := strings.Join(all, "\n")
	for _, want := range []string{"unexpected fields in frontmatter: version", "must be lowercase", "start or end with a hyphen", "consecutive hyphens", "must match skill name", "the limit is 1024"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}

	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if errs := skill.Validate(empty); len(errs) != 1 || !strings.Contains(errs[0].Error(), "missing required file") {
		t.Fatalf("missing SKILL.md: %v", errs)
	}
}

func TestScan(t *testing.T) {
	project := t.TempDir()
	user := t.TempDir()
	write(t, filepath.Join(project, "pdf-processing", "SKILL.md"), pdfSkill)
	write(t, filepath.Join(project, "pdf-processing", "scripts", "extract.sh"), "#!/bin/sh\necho hi\n")
	write(t, filepath.Join(project, "pdf-processing", "references", "REFERENCE.md"), "# Reference\n")
	write(t, filepath.Join(project, "group", "deep", "SKILL.md"), "---\nname: deep\ndescription: nested one level\n---\nDeep.\n")
	write(t, filepath.Join(project, "mismatch", "SKILL.md"), "---\nname: other-name\ndescription: loads anyway\n---\n")
	write(t, filepath.Join(project, "noname", "SKILL.md"), "---\ndescription: named after its folder\n---\n")
	write(t, filepath.Join(project, "broken", "SKILL.md"), "---\nname: broken\n---\n")
	write(t, filepath.Join(project, ".hidden", "SKILL.md"), "---\nname: hidden\ndescription: skipped\n---\n")
	write(t, filepath.Join(project, "node_modules", "x", "SKILL.md"), "---\nname: x\ndescription: skipped\n---\n")
	// The user-level copy is shadowed by the project's.
	write(t, filepath.Join(user, "pdf-processing", "SKILL.md"), "---\nname: pdf-processing\ndescription: user copy\n---\n")
	write(t, filepath.Join(user, "notes", "SKILL.md"), "---\nname: notes\ndescription: Take notes.\n---\n")

	set, err := skill.Scan(project, filepath.Join(project, "does-not-exist"), user)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "deep,noname,notes,other-name,pdf-processing" {
		t.Fatalf("names: %s", got)
	}
	if sk, _ := set.Get("pdf-processing"); !strings.HasPrefix(sk.Description, "Extract text") {
		t.Fatalf("project skill should win: %q", sk.Description)
	}
	w := ""
	for _, e := range set.Warnings() {
		w += e.Error() + "\n"
	}
	for _, want := range []string{"shadowed", "loaded anyway", "skipping"} {
		if !strings.Contains(w, want) {
			t.Errorf("warnings missing %q:\n%s", want, w)
		}
	}

	// A root that is itself a skill.
	one, err := skill.Scan(filepath.Join(user, "notes"))
	if err != nil || one.Len() != 1 {
		t.Fatalf("single-skill root: %v %d", err, one.Len())
	}
}

func TestPromptAndCatalog(t *testing.T) {
	var empty *skill.Set
	if empty.Prompt() != "" || empty.Tools() != nil || empty.Len() != 0 {
		t.Fatal("empty set must add nothing")
	}
	s1, _ := skill.Parse([]byte("---\nname: a\ndescription: Use <b> & \"c\"\n---\n"), "/a")
	set, err := skill.NewSet(s1)
	if err != nil {
		t.Fatal(err)
	}
	p := set.Prompt()
	if !strings.Contains(p, "<name>a</name>") || !strings.Contains(p, "Use &lt;b&gt; &amp; &#34;c&#34;") || !strings.Contains(p, skill.ActivateToolName) {
		t.Fatalf("prompt:\n%s", p)
	}
	if _, err := skill.NewSet(s1, s1); err == nil {
		t.Fatal("duplicate names must fail")
	}
}

func TestTools(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "pdf-processing")
	write(t, filepath.Join(dir, "SKILL.md"), pdfSkill)
	write(t, filepath.Join(dir, "scripts", "extract.sh"), "#!/bin/sh\n")
	write(t, filepath.Join(dir, "references", "REFERENCE.md"), "# Tables\nUse -layout.\n")
	write(t, filepath.Join(dir, "assets", "logo.bin"), "\xff\xfe\x00")
	write(t, filepath.Join(dir, ".git", "config"), "secret")
	write(t, filepath.Join(root, "outside.txt"), "outside")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(root, "outside.txt"), filepath.Join(dir, "link.txt")); err != nil {
			t.Fatal(err)
		}
	}
	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := tool.NewRegistry(set.Tools()...)
	if err != nil {
		t.Fatal(err)
	}
	defs, err := reg.ToolDefs()
	if err != nil || len(defs) != 2 {
		t.Fatalf("tool defs: %v %v", defs, err)
	}
	if !strings.Contains(string(mustJSON(t, defs)), `"enum":["pdf-processing"]`) {
		t.Fatalf("name enum missing: %s", mustJSON(t, defs))
	}

	call := func(name, args string) (string, error) {
		res := tool.ExecuteCalls(context.Background(), reg, []schema.ToolCall{{ID: "1", Name: name, Arguments: json.RawMessage(args)}})
		if res[0].Err != nil {
			return "", res[0].Err
		}
		var s string
		if jerr := json.Unmarshal(res[0].Output, &s); jerr != nil {
			t.Fatal(jerr)
		}
		return s, nil
	}

	out, err := call(skill.ActivateToolName, `{"name":"pdf-processing"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<skill_content name="pdf-processing">`, "# PDF processing", "<file>references/REFERENCE.md</file>", "<file>scripts/extract.sh</file>", "</skill_content>"} {
		if !strings.Contains(out, want) {
			t.Errorf("activate output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, ".git") || strings.Contains(out, "<file>SKILL.md</file>") || strings.Contains(out, "link.txt") {
		t.Errorf("activate output lists hidden, SKILL.md or linked files:\n%s", out)
	}
	if _, err := call(skill.ActivateToolName, `{"name":"nope"}`); !errors.Is(err, skill.ErrNotFound) {
		t.Fatalf("unknown skill: %v", err)
	}

	if got, err := call(skill.ReadToolName, `{"name":"pdf-processing","path":"references/REFERENCE.md"}`); err != nil || !strings.Contains(got, "Use -layout.") {
		t.Fatalf("read: %q %v", got, err)
	}
	for _, p := range []string{"../outside.txt", "/etc/passwd", "references/../../outside.txt", "", "assets/logo.bin", "references", "missing.md"} {
		if _, err := call(skill.ReadToolName, `{"name":"pdf-processing","path":`+string(mustJSON(t, p))+`}`); err == nil {
			t.Errorf("read %q should fail", p)
		}
	}
	if runtime.GOOS != "windows" {
		if _, err := call(skill.ReadToolName, `{"name":"pdf-processing","path":"link.txt"}`); err == nil {
			t.Error("a symlink out of the skill directory must not be readable")
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
