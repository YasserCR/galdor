package skill_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/skill"
)

// maxSkillFileBytes mirrors the documented 1 MiB cap on SKILL.md.
const maxSkillFileBytes = 1 << 20

func TestSkill_Path(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "notes")
	s := &skill.Skill{Dir: dir}
	if got, want := s.Path(), filepath.Join(dir, skill.FileName); got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	named := filepath.Join(root, "notes")
	write(t, filepath.Join(named, "SKILL.md"), "---\nname: notes\ndescription: Take notes.\n---\nWrite it down.\n")
	s, err := skill.Load(named)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "notes" || s.Description != "Take notes." || s.Body != "Write it down.\n" {
		t.Errorf("Load = %+v", s)
	}
	if !filepath.IsAbs(s.Dir) || s.Dir != named {
		t.Errorf("Dir = %q, want the absolute %q", s.Dir, named)
	}

	lower := filepath.Join(root, "lower")
	write(t, filepath.Join(lower, "skill.md"), "---\ndescription: lowercase file name\n---\n")
	s, err = skill.Load(lower)
	if err != nil {
		t.Fatalf("lowercase skill.md: %v", err)
	}
	if s.Name != "lower" {
		t.Errorf("Name = %q, want the directory name as fallback", s.Name)
	}
}

func TestLoad_SizeLimit(t *testing.T) {
	t.Parallel()
	header := "---\ndescription: big\n---\n"
	root := t.TempDir()

	atLimit := filepath.Join(root, "at-limit")
	write(t, filepath.Join(atLimit, "SKILL.md"), header+strings.Repeat("x", maxSkillFileBytes-len(header)))
	s, err := skill.Load(atLimit)
	if err != nil {
		t.Fatalf("a SKILL.md of exactly the limit should load: %v", err)
	}
	if len(s.Body) != maxSkillFileBytes-len(header) {
		t.Errorf("body length = %d, want the whole body", len(s.Body))
	}

	over := filepath.Join(root, "over")
	write(t, filepath.Join(over, "SKILL.md"), header+strings.Repeat("x", maxSkillFileBytes-len(header)+1))
	_, err = skill.Load(over)
	if err == nil || !strings.Contains(err.Error(), "SKILL.md is larger than 1048576 bytes") {
		t.Fatalf("err = %v, want the size limit error", err)
	}
}

func TestLoad_Errors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := skill.Load(empty); err == nil || !strings.Contains(err.Error(), "missing required file: SKILL.md") {
		t.Errorf("missing SKILL.md: err = %v", err)
	}

	// A directory named SKILL.md opens but cannot be read as a file.
	dirFile := filepath.Join(root, "dir-file")
	if err := os.MkdirAll(filepath.Join(dirFile, "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := skill.Load(dirFile); err == nil || strings.Contains(err.Error(), "missing required file") {
		t.Errorf("SKILL.md directory: err = %v, want a read error", err)
	}

	broken := filepath.Join(root, "broken")
	write(t, filepath.Join(broken, "SKILL.md"), "---\nname: broken\n---\n")
	_, err := skill.Load(broken)
	if err == nil || !strings.HasPrefix(err.Error(), "skill "+broken+": ") || !strings.Contains(err.Error(), "description") {
		t.Errorf("parse error: err = %v, want it prefixed with the skill directory", err)
	}

	if _, err := skill.Load("bad\x00dir"); err == nil {
		t.Error("a path with a NUL byte should not load")
	}
}

func validateMessages(t *testing.T, dir string) []string {
	t.Helper()
	errs := skill.Validate(dir)
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func TestValidate_Rules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		dir   string // directory name; defaults to "my-skill"
		front string
		want  []string // exact messages, in order; nil means valid
	}{
		{
			name:  "limits are inclusive and count characters",
			dir:   strings.Repeat("a", skill.MaxNameLen),
			front: "name: " + strings.Repeat("a", skill.MaxNameLen) + "\ndescription: " + strings.Repeat("é", skill.MaxDescriptionLen) + "\ncompatibility: " + strings.Repeat("é", skill.MaxCompatibilityLen),
		},
		{
			name:  "empty metadata and string allowed-tools are valid",
			front: "name: my-skill\ndescription: d\nmetadata:\nallowed-tools: Read Grep\nlicense: MIT",
		},
		{
			name:  "missing name and description",
			front: "license: MIT",
			want: []string{
				"missing required field in frontmatter: name",
				"missing required field in frontmatter: description",
			},
		},
		{
			name:  "empty required strings",
			front: "name: ''\ndescription: \"\"",
			want: []string{
				`field "name" must be a non-empty string`,
				`field "description" must be a non-empty string`,
			},
		},
		{
			name:  "non-scalar name and description",
			front: "name: [a]\ndescription:\n  k: v",
			want: []string{
				`field "name" must be a non-empty string`,
				`field "description" must be a non-empty string`,
			},
		},
		{
			name:  "name too long and with invalid characters",
			dir:   strings.Repeat("b", skill.MaxNameLen+1),
			front: "name: " + strings.Repeat("b", skill.MaxNameLen) + "_\ndescription: d",
			want: []string{
				`name "` + strings.Repeat("b", skill.MaxNameLen) + `_" is 65 characters; the limit is 64`,
				`name "` + strings.Repeat("b", skill.MaxNameLen) + `_" may contain only letters, digits and hyphens`,
				`directory name "` + strings.Repeat("b", skill.MaxNameLen+1) + `" must match skill name "` + strings.Repeat("b", skill.MaxNameLen) + `_"`,
			},
		},
		{
			name:  "compatibility empty",
			front: "name: my-skill\ndescription: d\ncompatibility: ''",
			want:  []string{`field "compatibility" must be a non-empty string`},
		},
		{
			name:  "compatibility too long",
			front: "name: my-skill\ndescription: d\ncompatibility: " + strings.Repeat("c", skill.MaxCompatibilityLen+1),
			want:  []string{"compatibility is 501 characters; the limit is 500"},
		},
		{
			name:  "wrong kinds for optional fields",
			front: "name: my-skill\ndescription: d\nlicense: [MIT]\nmetadata: text\nallowed-tools:\n  - Read",
			want: []string{
				`field "license" must be a string`,
				`field "metadata" must be a mapping of strings`,
				`field "allowed-tools" must be a space-separated string`,
			},
		},
		{
			name:  "unknown fields in document order",
			front: "x-b: 1\nname: my-skill\ndescription: d\nx-a: 2",
			want:  []string{"unexpected fields in frontmatter: x-b, x-a"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dirName := c.dir
			if dirName == "" {
				dirName = "my-skill"
			}
			dir := filepath.Join(t.TempDir(), dirName)
			write(t, filepath.Join(dir, "SKILL.md"), "---\n"+c.front+"\n---\n")
			got := validateMessages(t, dir)
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Fatalf("Validate =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}

func TestValidate_Unreadable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	missing := filepath.Join(root, "missing")
	if errs := skill.Validate(missing); len(errs) != 1 || !errors.Is(errs[0], fs.ErrNotExist) {
		t.Errorf("missing dir: %v, want one not-exist error", errs)
	}

	file := filepath.Join(root, "file")
	write(t, file, "x")
	if errs := skill.Validate(file); len(errs) != 1 || errs[0].Error() != "not a directory: "+file {
		t.Errorf("file: %v, want one not-a-directory error", errs)
	}

	noFront := filepath.Join(root, "no-front")
	write(t, filepath.Join(noFront, "SKILL.md"), "# no frontmatter\n")
	if errs := skill.Validate(noFront); len(errs) != 1 || !strings.Contains(errs[0].Error(), "must start with YAML frontmatter") {
		t.Errorf("no frontmatter: %v", errs)
	}

	badYAML := filepath.Join(root, "bad-yaml")
	write(t, filepath.Join(badYAML, "SKILL.md"), "---\nname: bad-yaml\nname: again\n---\n")
	if errs := skill.Validate(badYAML); len(errs) != 1 || !strings.Contains(errs[0].Error(), `duplicate key "name"`) {
		t.Errorf("bad YAML: %v", errs)
	}
}
