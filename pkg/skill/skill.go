package skill

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FileName is the file that makes a directory a skill.
const FileName = "SKILL.md"

// Limits from the Agent Skills specification.
const (
	MaxNameLen          = 64
	MaxDescriptionLen   = 1024
	MaxCompatibilityLen = 500
)

// maxSkillFile caps how much of a SKILL.md is read.
const maxSkillFile = 1 << 20

// Skill is one loaded skill: a directory holding a SKILL.md file and any
// scripts, references or assets it bundles.
type Skill struct {
	// Name identifies the skill. It should match the directory name.
	Name string

	// Description says what the skill does and when to use it. Agents
	// see it before they decide to load the skill.
	Description string

	// License names the skill's license or a bundled license file.
	License string

	// Compatibility describes environment requirements, such as the
	// packages or network access the skill needs.
	Compatibility string

	// Metadata holds the frontmatter's free-form string properties.
	Metadata map[string]string

	// AllowedTools lists the tools the skill declares as pre-approved,
	// from the space-separated allowed-tools field. It is advisory:
	// nothing in this package grants or enforces it.
	AllowedTools []string

	// Extra holds top-level frontmatter fields the specification does
	// not define, as written. Validate reports them.
	Extra map[string]string

	// Body is the Markdown after the frontmatter: the instructions an
	// agent reads when it activates the skill.
	Body string

	// Dir is the skill's directory, as an absolute path.
	Dir string
}

// Path returns the absolute path of the skill's SKILL.md file.
func (s *Skill) Path() string { return filepath.Join(s.Dir, FileName) }

// Parse reads a SKILL.md document. It checks only what it needs to build
// a Skill: frontmatter that parses and a non-empty description. Use
// Validate for the full rule set. dir is recorded as the skill's
// directory; it may be empty.
func Parse(doc []byte, dir string) (*Skill, error) {
	front, body, err := splitFrontmatter(doc)
	if err != nil {
		return nil, err
	}
	fields, order, err := parseFrontmatter(front)
	if err != nil {
		return nil, err
	}
	s := &Skill{Body: body, Dir: dir}
	for _, key := range order {
		v := fields[key]
		switch key {
		case "name", "description", "license", "compatibility":
			if v.kind != kindScalar {
				return nil, fmt.Errorf("field %q must be a string", key)
			}
			text := strings.TrimSpace(v.scalar)
			switch key {
			case "name":
				s.Name = text
			case "description":
				s.Description = text
			case "license":
				s.License = text
			case "compatibility":
				s.Compatibility = text
			}
		case "metadata":
			switch {
			case v.kind == kindMap:
				s.Metadata = v.m
			case v.kind == kindScalar && v.scalar == "":
			default:
				return nil, errors.New("field \"metadata\" must be a mapping of strings")
			}
		case "allowed-tools":
			switch v.kind {
			case kindScalar:
				s.AllowedTools = strings.Fields(v.scalar)
			case kindSeq:
				for _, t := range v.seq {
					if t = strings.TrimSpace(t); t != "" {
						s.AllowedTools = append(s.AllowedTools, t)
					}
				}
			default:
				return nil, errors.New("field \"allowed-tools\" must be a string")
			}
		default:
			if s.Extra == nil {
				s.Extra = map[string]string{}
			}
			switch v.kind {
			case kindScalar:
				s.Extra[key] = v.scalar
			case kindSeq:
				s.Extra[key] = strings.Join(v.seq, " ")
			default:
				parts := make([]string, 0, len(v.keys))
				for _, k := range v.keys {
					parts = append(parts, k+": "+v.m[k])
				}
				s.Extra[key] = strings.Join(parts, ", ")
			}
		}
	}
	if s.Description == "" {
		return nil, errors.New("missing required field in frontmatter: description")
	}
	return s, nil
}

// Load reads the skill in dir. Like Parse it is lenient: a name that
// breaks the naming rules or does not match the directory still loads.
// A missing name falls back to the directory name. Validate reports
// what Load lets through.
func Load(dir string) (*Skill, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	doc, err := readSkillFile(abs)
	if err != nil {
		return nil, err
	}
	s, err := Parse(doc, abs)
	if err != nil {
		return nil, fmt.Errorf("skill %s: %w", abs, err)
	}
	if s.Name == "" {
		s.Name = filepath.Base(abs)
	}
	return s, nil
}

// readSkillFile reads dir/SKILL.md, accepting a lowercase skill.md too.
func readSkillFile(dir string) ([]byte, error) {
	// #nosec G304 -- reading the skill file of a directory the caller chose is the point.
	f, err := os.Open(filepath.Join(dir, FileName))
	if errors.Is(err, os.ErrNotExist) {
		f, err = os.Open(filepath.Join(dir, strings.ToLower(FileName))) // #nosec G304 -- as above
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("skill %s: missing required file: %s", dir, FileName)
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	doc, err := io.ReadAll(io.LimitReader(f, maxSkillFile+1))
	if err != nil {
		return nil, err
	}
	if len(doc) > maxSkillFile {
		return nil, fmt.Errorf("skill %s: %s is larger than %d bytes", dir, FileName, maxSkillFile)
	}
	return doc, nil
}

// Validate checks the skill in dir against the Agent Skills
// specification and returns every problem it finds, or nil when the
// skill is valid.
func Validate(dir string) []error {
	info, err := os.Stat(dir)
	switch {
	case err != nil:
		return []error{err}
	case !info.IsDir():
		return []error{fmt.Errorf("not a directory: %s", dir)}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return []error{err}
	}
	doc, err := readSkillFile(abs)
	if err != nil {
		return []error{err}
	}
	front, _, err := splitFrontmatter(doc)
	if err != nil {
		return []error{err}
	}
	fields, order, err := parseFrontmatter(front)
	if err != nil {
		return []error{err}
	}
	var errs []error
	var unknown []string
	for _, k := range order {
		switch k {
		case "name", "description", "license", "compatibility", "metadata", "allowed-tools":
		default:
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		errs = append(errs, fmt.Errorf("unexpected fields in frontmatter: %s", strings.Join(unknown, ", ")))
	}
	for _, k := range []string{"name", "description"} {
		if _, ok := fields[k]; !ok {
			errs = append(errs, fmt.Errorf("missing required field in frontmatter: %s", k))
		}
	}
	if v, ok := fields["name"]; ok {
		if v.kind != kindScalar || strings.TrimSpace(v.scalar) == "" {
			errs = append(errs, errors.New("field \"name\" must be a non-empty string"))
		} else {
			errs = append(errs, checkName(strings.TrimSpace(v.scalar), filepath.Base(abs))...)
		}
	}
	if v, ok := fields["description"]; ok {
		d := strings.TrimSpace(v.scalar)
		switch {
		case v.kind != kindScalar || d == "":
			errs = append(errs, errors.New("field \"description\" must be a non-empty string"))
		case utf8.RuneCountInString(d) > MaxDescriptionLen:
			errs = append(errs, fmt.Errorf("description is %d characters; the limit is %d", utf8.RuneCountInString(d), MaxDescriptionLen))
		}
	}
	if v, ok := fields["compatibility"]; ok {
		c := strings.TrimSpace(v.scalar)
		switch {
		case v.kind != kindScalar || c == "":
			errs = append(errs, errors.New("field \"compatibility\" must be a non-empty string"))
		case utf8.RuneCountInString(c) > MaxCompatibilityLen:
			errs = append(errs, fmt.Errorf("compatibility is %d characters; the limit is %d", utf8.RuneCountInString(c), MaxCompatibilityLen))
		}
	}
	if v, ok := fields["license"]; ok && v.kind != kindScalar {
		errs = append(errs, errors.New("field \"license\" must be a string"))
	}
	if v, ok := fields["metadata"]; ok && v.kind != kindMap && (v.kind != kindScalar || v.scalar != "") {
		errs = append(errs, errors.New("field \"metadata\" must be a mapping of strings"))
	}
	if v, ok := fields["allowed-tools"]; ok && v.kind != kindScalar {
		errs = append(errs, errors.New("field \"allowed-tools\" must be a space-separated string"))
	}
	return errs
}

// checkName applies the specification's naming rules.
func checkName(name, dirName string) []error {
	var errs []error
	if n := utf8.RuneCountInString(name); n > MaxNameLen {
		errs = append(errs, fmt.Errorf("name %q is %d characters; the limit is %d", name, n, MaxNameLen))
	}
	if strings.ToLower(name) != name {
		errs = append(errs, fmt.Errorf("name %q must be lowercase", name))
	}
	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		errs = append(errs, fmt.Errorf("name %q must not start or end with a hyphen", name))
	}
	if strings.Contains(name, "--") {
		errs = append(errs, fmt.Errorf("name %q must not contain consecutive hyphens", name))
	}
	for _, r := range name {
		if r != '-' && !unicode.IsDigit(r) && !unicode.IsLetter(r) {
			errs = append(errs, fmt.Errorf("name %q may contain only letters, digits and hyphens", name))
			break
		}
	}
	if name != dirName {
		errs = append(errs, fmt.Errorf("directory name %q must match skill name %q", dirName, name))
	}
	return errs
}

// nameProblem reports why a loaded skill's name would fail Validate, or
// "" when it would pass.
func nameProblem(s *Skill) string {
	errs := checkName(s.Name, filepath.Base(s.Dir))
	if len(errs) == 0 {
		return ""
	}
	return errs[0].Error()
}
