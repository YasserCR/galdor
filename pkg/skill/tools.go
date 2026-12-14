package skill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/YasserCR/galdor/internal/jsonschema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// Tool names used by Tools and named in Prompt.
const (
	ActivateToolName = "activate_skill"
	ReadToolName     = "read_skill_file"
)

// Resource limits for the tools.
const (
	// MaxReadBytes caps what read_skill_file returns from one file.
	MaxReadBytes = 256 << 10
	// maxListedResources caps the file list activate_skill returns.
	maxListedResources = 200
)

// ErrNotFound is returned for a skill name the Set does not hold.
var ErrNotFound = errors.New("skill: no such skill")

// Tools returns the tools that let a model load skills on demand:
//
//   - activate_skill returns a skill's instructions, wrapped in a
//     <skill_content> element together with the list of other files the
//     skill bundles.
//   - read_skill_file returns one of those files, given the skill name
//     and a path relative to the skill's directory. Paths cannot leave
//     the skill's directory, symbolic links included.
//
// Neither tool runs anything: bundled scripts are listed and can be
// read, not executed. Tools returns nil for an empty Set.
func (s *Set) Tools() []tool.AnyTool {
	if s.Len() == 0 {
		return nil
	}
	return []tool.AnyTool{activateTool{s}, readTool{s}}
}

// Activate returns the content activate_skill gives the model for the
// named skill.
func (s *Set) Activate(name string) (string, error) {
	sk, ok := s.Get(name)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<skill_content name=\"%s\">\n", html.EscapeString(sk.Name))
	b.WriteString(strings.TrimSpace(sk.Body))
	b.WriteString("\n")
	files, more := resources(sk.Dir)
	if len(files) > 0 {
		b.WriteString("\nOther files in this skill, by path relative to its directory. Read one with " +
			ReadToolName + " only when the instructions call for it.\n<skill_resources>\n")
		for _, f := range files {
			b.WriteString("<file>")
			b.WriteString(html.EscapeString(f))
			b.WriteString("</file>\n")
		}
		if more {
			b.WriteString("<!-- more files not listed -->\n")
		}
		b.WriteString("</skill_resources>\n")
	}
	b.WriteString("</skill_content>")
	return b.String(), nil
}

// ReadFile returns a file bundled with the named skill. rel is a
// slash-separated path relative to the skill's directory. The file must
// stay inside that directory, be UTF-8 text and be at most MaxReadBytes
// long.
func (s *Set) ReadFile(name, rel string) (string, error) {
	sk, ok := s.Get(name)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"))
	if rel == "" || clean == "." || path.IsAbs(clean) || !fs.ValidPath(clean) {
		return "", fmt.Errorf("skill: %q is not a path inside skill %q", rel, name)
	}
	root, err := os.OpenRoot(sk.Dir)
	if err != nil {
		return "", fmt.Errorf("skill: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.FromSlash(clean))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("skill: %q does not exist in skill %q", clean, name)
		}
		return "", fmt.Errorf("skill: cannot read %q in skill %q", clean, name)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("skill: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("skill: %q in skill %q is not a file", clean, name)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxReadBytes+1))
	if err != nil {
		return "", fmt.Errorf("skill: %w", err)
	}
	if len(data) > MaxReadBytes {
		return "", fmt.Errorf("skill: %q in skill %q is %d bytes; the limit is %d", clean, name, info.Size(), MaxReadBytes)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("skill: %q in skill %q is not a text file", clean, name)
	}
	return string(data), nil
}

// resources lists the files in a skill directory other than SKILL.md,
// skipping hidden entries and symbolic links.
func resources(dir string) (files []string, more bool) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || p == dir {
			// An unreadable entry is left out of the list.
			return nil //nolint:nilerr // the listing is best effort
		}
		if strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return nil //nolint:nilerr // the listing is best effort
		}
		rel = filepath.ToSlash(rel)
		if rel == FileName || rel == strings.ToLower(FileName) {
			return nil
		}
		if len(files) == maxListedResources {
			more = true
			return fs.SkipAll
		}
		files = append(files, rel)
		return nil
	})
	sort.Strings(files)
	return files, more
}

func nameSchema(s *Set) *jsonschema.Schema {
	enum := make([]any, 0, s.Len())
	for _, n := range s.Names() {
		enum = append(enum, n)
	}
	return &jsonschema.Schema{Type: "string", Description: "The skill's name.", Enum: enum}
}

func closed() *bool { f := false; return &f }

type activateTool struct{ s *Set }

func (activateTool) Name() string { return ActivateToolName }
func (activateTool) Description() string {
	return "Load a skill's instructions. Call it when a task matches one of the available skills, before starting the task."
}
func (t activateTool) Schema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Properties:           map[string]*jsonschema.Schema{"name": nameSchema(t.s)},
		Required:             []string{"name"},
		AdditionalProperties: closed(),
	}
}
func (t activateTool) ExecuteJSON(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("%w: %s", tool.ErrInvalidInput, err.Error())
	}
	out, err := t.s.Activate(in.Name)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

type readTool struct{ s *Set }

func (readTool) Name() string { return ReadToolName }
func (readTool) Description() string {
	return "Read a file bundled with a skill, such as a reference document or a template, by its path relative to the skill's directory."
}
func (t readTool) Schema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"name": nameSchema(t.s),
			"path": {Type: "string", Description: "Path relative to the skill's directory, for example references/REFERENCE.md."},
		},
		Required:             []string{"name", "path"},
		AdditionalProperties: closed(),
	}
}
func (t readTool) ExecuteJSON(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("%w: %s", tool.ErrInvalidInput, err.Error())
	}
	out, err := t.s.ReadFile(in.Name, in.Path)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
