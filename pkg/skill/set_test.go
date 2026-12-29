package skill_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/skill"
)

func skillDoc(name, description string) string {
	return "---\nname: " + name + "\ndescription: " + description + "\n---\n"
}

func warningsText(s *skill.Set) string {
	var b strings.Builder
	for _, w := range s.Warnings() {
		b.WriteString(w.Error())
		b.WriteString("\n")
	}
	return b.String()
}

func TestNewSet(t *testing.T) {
	t.Parallel()
	b := &skill.Skill{Name: "b", Description: "second"}
	a := &skill.Skill{Name: "a", Description: "first"}
	set, err := skill.NewSet(b, a)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "a,b" {
		t.Errorf("Names = %s, want sorted a,b", got)
	}
	skills := set.Skills()
	if len(skills) != 2 || skills[0] != a || skills[1] != b {
		t.Errorf("Skills = %v, want [a b]", skills)
	}
	// Skills returns a copy.
	skills[0] = nil
	if set.Skills()[0] != a {
		t.Error("changing the returned slice changed the Set")
	}
	if got, ok := set.Get("b"); !ok || got != b {
		t.Errorf("Get(b) = %v, %v", got, ok)
	}
	if _, ok := set.Get("c"); ok {
		t.Error("Get(c) found a skill that is not in the Set")
	}
	if len(set.Warnings()) != 0 {
		t.Errorf("NewSet recorded warnings: %v", set.Warnings())
	}

	for _, tc := range []struct {
		name   string
		skills []*skill.Skill
		want   string
	}{
		{"nil skill", []*skill.Skill{a, nil}, "skill: nil skill"},
		{"unnamed skill", []*skill.Skill{{Description: "d"}}, "skill: skill without a name"},
		{"duplicate", []*skill.Skill{a, {Name: "a"}}, `skill: two skills named "a"`},
	} {
		if _, err := skill.NewSet(tc.skills...); err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestSet_NilAndEmpty(t *testing.T) {
	t.Parallel()
	var nilSet *skill.Set
	if nilSet.Skills() != nil {
		t.Error("nil Set: Skills should be nil")
	}
	if _, ok := nilSet.Get("a"); ok {
		t.Error("nil Set: Get found a skill")
	}
	if n := nilSet.Names(); len(n) != 0 {
		t.Errorf("nil Set: Names = %v", n)
	}
	if nilSet.Catalog() != "" {
		t.Error("nil Set: Catalog should be empty")
	}
	if w := nilSet.Warnings(); w != nil {
		t.Errorf("nil Set: Warnings = %v, want nil", w)
	}
	if nilSet.Len() != 0 || nilSet.Prompt() != "" || nilSet.Tools() != nil {
		t.Error("nil Set must add nothing")
	}
	if _, err := nilSet.Activate("a"); !errors.Is(err, skill.ErrNotFound) {
		t.Errorf("nil Set: Activate err = %v, want ErrNotFound", err)
	}
	if _, err := nilSet.ReadFile("a", "x.md"); !errors.Is(err, skill.ErrNotFound) {
		t.Errorf("nil Set: ReadFile err = %v, want ErrNotFound", err)
	}

	empty, err := skill.NewSet()
	if err != nil {
		t.Fatal(err)
	}
	if empty.Len() != 0 || empty.Catalog() != "" || empty.Prompt() != "" || empty.Tools() != nil {
		t.Error("empty Set must add nothing")
	}
}

func TestSet_Catalog(t *testing.T) {
	t.Parallel()
	set, err := skill.NewSet(
		&skill.Skill{Name: "zeta", Description: "Last."},
		&skill.Skill{Name: "alpha", Description: "First <one>."},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := "<available_skills>\n" +
		"<skill>\n<name>alpha</name>\n<description>First &lt;one&gt;.</description>\n</skill>\n" +
		"<skill>\n<name>zeta</name>\n<description>Last.</description>\n</skill>\n" +
		"</available_skills>"
	if got := set.Catalog(); got != want {
		t.Fatalf("Catalog =\n%s\nwant\n%s", got, want)
	}
	p := set.Prompt()
	if !strings.HasSuffix(p, "\n\n"+want) || !strings.Contains(p, skill.ReadToolName) {
		t.Errorf("Prompt does not end with the catalog or name the read tool:\n%s", p)
	}
}

func TestScan_RootErrors(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	write(t, file, "x")
	if _, err := skill.Scan(file); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("file root: err = %v", err)
	}
	// A later bad root fails the whole Scan, even after a good one.
	good := t.TempDir()
	write(t, filepath.Join(good, "a", "SKILL.md"), skillDoc("a", "d"))
	if set, err := skill.Scan(good, file); err == nil {
		t.Errorf("Scan(good, file) = %v, want an error", set.Names())
	}
	if _, err := skill.Scan("bad\x00root"); err == nil {
		t.Error("a root that cannot be resolved should fail Scan")
	}
}

func TestScan_DepthLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Directory depth 5 below the root is scanned; depth 6 is not.
	five := filepath.Join(root, "l1", "l2", "l3", "l4", "five")
	six := filepath.Join(root, "m1", "m2", "m3", "m4", "m5", "six")
	write(t, filepath.Join(five, "SKILL.md"), skillDoc("five", "at depth five"))
	write(t, filepath.Join(six, "SKILL.md"), skillDoc("six", "at depth six"))

	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "five" {
		t.Fatalf("Names = %s, want five", got)
	}
}

func TestScan_DoesNotDescendIntoSkills(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "outer", "SKILL.md"), skillDoc("outer", "d"))
	write(t, filepath.Join(root, "outer", "inner", "SKILL.md"), skillDoc("inner", "d"))
	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "outer" {
		t.Fatalf("Names = %s, want outer only", got)
	}
}

func TestScan_IgnoresSkillFileThatIsADirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "odd", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "odd", "nested", "SKILL.md"), skillDoc("nested", "d"))
	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "nested" {
		t.Fatalf("Names = %s, want nested", got)
	}
	if w := warningsText(set); w != "" {
		t.Errorf("unexpected warnings:\n%s", w)
	}
}

func TestScan_DirectoryLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "a-first", "SKILL.md"), skillDoc("a-first", "found before the limit"))
	// The root and a-first count toward the limit too, so these push the
	// walk past it before it reaches z-last.
	for i := range 2000 {
		if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("d%04d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(root, "z-last", "SKILL.md"), skillDoc("z-last", "beyond the limit"))

	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(set.Names(), ","); got != "a-first" {
		t.Fatalf("Names = %s, want a-first only", got)
	}
	if w := warningsText(set); !strings.Contains(w, "stopped scanning "+root+" after 2000 directories") {
		t.Errorf("warnings missing the directory limit:\n%s", w)
	}
}

func TestScan_WarningsAreACopy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "Bad", "SKILL.md"), skillDoc("Bad", "uppercase name"))
	set, err := skill.Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	w := set.Warnings()
	if len(w) != 1 || !strings.Contains(w[0].Error(), `loaded anyway: name "Bad" must be lowercase`) {
		t.Fatalf("Warnings = %v", w)
	}
	w[0] = nil
	if set.Warnings()[0] == nil {
		t.Error("changing the returned slice changed the Set")
	}
}

// makeUnreadable removes all permissions from dir and restores them at
// cleanup. It skips the test where permissions do not stop reads
// (Windows, or a privileged user).
func makeUnreadable(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not block reads on Windows")
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) }) // #nosec G302 -- restoring a test directory
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("permissions do not block reads for this user")
	}
}

func TestScan_UnreadableDirectories(t *testing.T) {
	t.Parallel()
	t.Run("below the root is skipped with a warning", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		write(t, filepath.Join(root, "ok", "SKILL.md"), skillDoc("ok", "d"))
		locked := filepath.Join(root, "locked")
		write(t, filepath.Join(locked, "hidden", "SKILL.md"), skillDoc("hidden", "d"))
		makeUnreadable(t, locked)

		set, err := skill.Scan(root)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(set.Names(), ","); got != "ok" {
			t.Errorf("Names = %s, want ok", got)
		}
		if w := warningsText(set); !strings.Contains(w, "skipping "+locked) {
			t.Errorf("warnings missing the unreadable directory:\n%s", w)
		}
	})
	t.Run("the root itself is an error", func(t *testing.T) {
		t.Parallel()
		root := filepath.Join(t.TempDir(), "root")
		if err := os.Mkdir(root, 0o755); err != nil {
			t.Fatal(err)
		}
		makeUnreadable(t, root)
		if _, err := skill.Scan(root); err == nil || !strings.HasPrefix(err.Error(), "skill: ") {
			t.Errorf("err = %v, want a scan error", err)
		}
	})
}
