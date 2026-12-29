package skill

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Scan limits, so a root pointed at a large tree stays cheap.
const (
	maxScanDepth = 5
	maxScanDirs  = 2000
)

// Set is a collection of skills with unique names. Build one with Scan
// or NewSet. A Set is immutable and safe for concurrent use.
type Set struct {
	skills   []*Skill
	byName   map[string]*Skill
	warnings []error
}

// NewSet builds a Set from loaded skills. Two skills with the same name
// are an error.
func NewSet(skills ...*Skill) (*Set, error) {
	s := &Set{byName: map[string]*Skill{}}
	for _, sk := range skills {
		if sk == nil {
			return nil, errors.New("skill: nil skill")
		}
		if sk.Name == "" {
			return nil, errors.New("skill: skill without a name")
		}
		if _, dup := s.byName[sk.Name]; dup {
			return nil, fmt.Errorf("skill: two skills named %q", sk.Name)
		}
		s.byName[sk.Name] = sk
		s.skills = append(s.skills, sk)
	}
	s.sort()
	return s, nil
}

// Scan finds skills under each root directory, in priority order: when
// two skills share a name, the one found under the earlier root wins.
//
// A root that holds a SKILL.md is itself a skill. Otherwise Scan looks
// for skill directories below it, a few levels deep, skipping hidden
// directories and node_modules, and does not descend into a skill. A
// root that does not exist is skipped, so the usual locations
// (.agents/skills in a project, ~/.agents/skills) can be listed whether
// or not they are there.
//
// Scan is lenient, the way agent clients are expected to be: a skill
// whose name breaks the naming rules still loads, and a skill that
// cannot be parsed is skipped. Each such case is recorded in Warnings.
// Scan fails only when a root cannot be read.
func Scan(roots ...string) (*Set, error) {
	s := &Set{byName: map[string]*Skill{}}
	for _, root := range roots {
		if err := s.scanRoot(root); err != nil {
			return nil, err
		}
	}
	s.sort()
	return s, nil
}

func (s *Set) scanRoot(root string) error {
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	info, err := os.Stat(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("skill: %w", err)
	case !info.IsDir():
		return fmt.Errorf("skill: %s is not a directory", abs)
	}
	dirs := 0
	return filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == abs {
				return fmt.Errorf("skill: %w", err)
			}
			s.warn(fmt.Errorf("skill: skipping %s: %w", path, err))
			return fs.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		if path != abs {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" {
				return fs.SkipDir
			}
			if depth(abs, path) > maxScanDepth {
				return fs.SkipDir
			}
		}
		if dirs++; dirs > maxScanDirs {
			s.warn(fmt.Errorf("skill: stopped scanning %s after %d directories", abs, maxScanDirs))
			return fs.SkipAll
		}
		if !hasSkillFile(path) {
			return nil
		}
		sk, err := Load(path)
		if err != nil {
			s.warn(fmt.Errorf("skill: skipping %s: %w", path, err))
			return fs.SkipDir
		}
		s.add(sk)
		return fs.SkipDir
	})
}

func (s *Set) add(sk *Skill) {
	if prev, dup := s.byName[sk.Name]; dup {
		s.warn(fmt.Errorf("skill: %s is shadowed by %s, which has the same name %q", sk.Dir, prev.Dir, sk.Name))
		return
	}
	if p := nameProblem(sk); p != "" {
		s.warn(fmt.Errorf("skill: %s loaded anyway: %s", sk.Dir, p))
	}
	s.byName[sk.Name] = sk
	s.skills = append(s.skills, sk)
}

func (s *Set) warn(err error) { s.warnings = append(s.warnings, err) }

func (s *Set) sort() {
	sort.Slice(s.skills, func(i, j int) bool { return s.skills[i].Name < s.skills[j].Name })
}

func hasSkillFile(dir string) bool {
	for _, name := range []string{FileName, strings.ToLower(FileName)} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func depth(root, path string) int {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." {
		return 0
	}
	return strings.Count(rel, string(filepath.Separator)) + 1
}

// Warnings returns the problems Scan let through or skipped over.
func (s *Set) Warnings() []error {
	if s == nil {
		return nil
	}
	return append([]error(nil), s.warnings...)
}

// Len returns the number of skills.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return len(s.skills)
}

// Skills returns the skills sorted by name.
func (s *Set) Skills() []*Skill {
	if s == nil {
		return nil
	}
	return append([]*Skill(nil), s.skills...)
}

// Get returns the skill with the given name.
func (s *Set) Get(name string) (*Skill, bool) {
	if s == nil {
		return nil, false
	}
	sk, ok := s.byName[name]
	return sk, ok
}

// Names returns the skill names in sorted order.
func (s *Set) Names() []string {
	out := make([]string, 0, s.Len())
	for _, sk := range s.Skills() {
		out = append(out, sk.Name)
	}
	return out
}

// Catalog returns the skills' names and descriptions as an
// <available_skills> block, the form recommended for putting a skill
// catalog in front of a model. It returns "" for an empty Set.
func (s *Set) Catalog() string {
	if s.Len() == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<available_skills>\n")
	for _, sk := range s.skills {
		b.WriteString("<skill>\n<name>")
		b.WriteString(html.EscapeString(sk.Name))
		b.WriteString("</name>\n<description>")
		b.WriteString(html.EscapeString(sk.Description))
		b.WriteString("</description>\n</skill>\n")
	}
	b.WriteString("</available_skills>")
	return b.String()
}

// Prompt returns system-prompt text that tells the model which skills
// exist and how to load them with the tools from Tools. It returns ""
// for an empty Set, so it can be appended unconditionally.
func (s *Set) Prompt() string {
	if s.Len() == 0 {
		return ""
	}
	return "You have skills: packaged instructions for specific tasks. " +
		"When a task matches a skill's description, call the " + ActivateToolName +
		" tool with the skill's name before you start, then follow the instructions it returns. " +
		"A skill may point to other files by paths relative to the skill's directory; read one with the " +
		ReadToolName + " tool only when the instructions call for it.\n\n" + s.Catalog()
}
