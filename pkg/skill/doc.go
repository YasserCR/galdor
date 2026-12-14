// Package skill loads Agent Skills and offers them to a model.
//
// A skill is a directory with a SKILL.md file: YAML frontmatter naming
// the skill and saying when to use it, followed by Markdown
// instructions. The directory may also bundle reference documents,
// templates and scripts. The format is the open Agent Skills
// specification (agentskills.io).
//
// Skills reach the model in stages, so a large library costs little
// context until it is used:
//
//   - Set.Prompt goes in the system prompt. It lists each skill's name
//     and description.
//   - Set.Tools gives the model activate_skill, which returns a skill's
//     instructions, and read_skill_file, which returns one of the
//     skill's other files.
//
// A typical setup:
//
//	skills, err := skill.Scan(".agents/skills", filepath.Join(home, ".agents/skills"))
//	if err != nil { ... }
//	for _, w := range skills.Warnings() { log.Print(w) }
//	reg, _ := tool.NewRegistry(append(myTools, skills.Tools()...)...)
//	answer, err := agent.Run(ctx, agent.Config{Provider: p, Model: m, Tools: reg},
//		question, systemPrompt+"\n\n"+skills.Prompt())
//
// Skills are instructions the model will follow, so load them only from
// directories you trust. Nothing in this package runs a skill's
// scripts; to let a model run them, give it your own sandboxed tool.
// The allowed-tools field is parsed into Skill.AllowedTools and is not
// enforced.
package skill
