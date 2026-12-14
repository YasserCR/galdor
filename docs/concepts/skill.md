# Skill

`pkg/skill` loads [Agent Skills](https://agentskills.io) and offers them to a model. A skill is a directory with a `SKILL.md` file: YAML frontmatter that names the skill and says when to use it, then Markdown instructions. The directory can also hold reference documents, templates and scripts.

Skills reach the model in stages, so a large library costs little context until a skill is used. The system prompt lists each skill's name and description. When a task matches, the model calls `activate_skill` to read the instructions, and `read_skill_file` to read any other file the instructions point to.

## The shape

```go
type Skill struct {
    Name, Description, License, Compatibility string
    Metadata     map[string]string
    AllowedTools []string          // parsed, not enforced
    Extra        map[string]string // frontmatter fields the specification does not define
    Body         string            // the Markdown instructions
    Dir          string            // absolute path of the skill directory
}

func Parse(doc []byte, dir string) (*Skill, error)
func Load(dir string) (*Skill, error)
func Validate(dir string) []error

func Scan(roots ...string) (*Set, error)
func NewSet(skills ...*Skill) (*Set, error)

func (s *Set) Prompt() string            // system-prompt text: instructions plus the catalog
func (s *Set) Catalog() string           // the <available_skills> block alone
func (s *Set) Tools() []tool.AnyTool     // activate_skill and read_skill_file
func (s *Set) Activate(name string) (string, error)
func (s *Set) ReadFile(name, rel string) (string, error)
func (s *Set) Warnings() []error
```

A skill directory looks like this:

```
pdf-processing/
├── SKILL.md
├── scripts/extract.sh
└── references/REFERENCE.md
```

```markdown
---
name: pdf-processing
description: Extract text and tables from PDF files. Use when the user mentions PDFs.
metadata:
  author: example-org
---

# PDF processing

Run scripts/extract.sh. If tables come out wrong, read references/REFERENCE.md.
```

## Things you do with it

### 1. Give an agent your skills

```go
home, _ := os.UserHomeDir()
skills, err := skill.Scan(".agents/skills", filepath.Join(home, ".agents/skills"))
if err != nil { return err }
for _, w := range skills.Warnings() {
    log.Print(w)
}

reg, err := tool.NewRegistry(append(myTools, skills.Tools()...)...)
if err != nil { return err }

answer, err := agent.Run(ctx, agent.Config{Provider: p, Model: m, Tools: reg},
    question, "You are a helpful assistant.\n\n"+skills.Prompt())
```

`Scan` takes roots in priority order. When two skills share a name, the one under the earlier root wins, and the other is reported in `Warnings`. A root that does not exist is skipped, so you can always list the usual locations. A root that holds a `SKILL.md` is itself one skill. Otherwise `Scan` looks for skill directories below it, a few levels deep, skipping hidden directories and `node_modules`.

`Prompt` and `Tools` return nothing for an empty set, so the code above works when no skills are installed.

### 2. Check a skill before you publish it

`Validate` applies every rule of the specification and returns all the problems it finds:

```go
for _, err := range skill.Validate("skills/pdf-processing") {
    fmt.Println(err)
}
```

It checks that the name is lowercase letters, digits and single hyphens, at most 64 characters, and matches the directory. It also checks that the description is at most 1,024 characters and that no undefined fields are present.

### 3. Keep skill instructions through compaction

When the conversation is compacted, keep what `activate_skill` returned, so the model does not lose instructions it is following:

```go
summarize, _ := compact.Summarize(compact.SummarizeConfig{
    Provider: p, Model: "claude-haiku-5-5", Threshold: 150_000,
    KeepTools: []string{skill.ActivateToolName},
})
```

## Gotchas

- **Loading is lenient, `Validate` is strict.** `Scan` and `Load` accept a skill whose name breaks the naming rules or does not match its directory, and record a warning. A skill with no description, or with frontmatter that does not parse, is skipped. A missing name falls back to the directory name.
- **Skills are instructions the model follows.** Load them only from directories you trust, and do not scan a repository you have not reviewed.
- **Scripts do not run.** `activate_skill` lists a skill's scripts and `read_skill_file` can return their source, but nothing executes them. To let a model run them, give it your own sandboxed tool.
- **`allowed-tools` is not enforced.** It is parsed into `Skill.AllowedTools` for your own policy code.
- **`read_skill_file` stays inside the skill.** It refuses absolute paths, paths that climb out with `..`, and symbolic links that lead outside the skill directory. It returns UTF-8 text only, up to 256 KiB.
- **The frontmatter parser covers what skills use.** It reads plain, quoted and block scalars, flat mappings and lists. It does not support anchors, aliases, tags or nested collections, and reports them as errors.

## See also

- [Agent](agent.md) — the loop the tools plug into.
- [Compact](compact.md) — keeping skill content when the conversation is shortened.
- [Tool](tool.md) — registries and tool execution.
