# diff-review

A code review bot. Give it a unified diff and it reports problems on the
lines the diff adds, as JSON findings with a file, a line, a severity
and a fix.

```
diff ──▶ secrets guard ──▶ reviewer (ReAct agent) ──▶ grounding guard ──▶ findings
         blocks a diff        loads the skills          every finding must
         that adds a          the diff needs:           point at a line
         credential           go-errors, sql-safety,    the diff adds
                              concurrency
```

## Run it

Run it from this directory:

```bash
go run . testdata/diffs/sql-injection.diff
go run . testdata/diffs/clean.diff
go run . testdata/diffs/secret.diff          # refused: adds an AWS key
git -C /path/to/repo diff | go run .         # review your own change
go run . -json testdata/diffs/map-race.diff
```

It exits 1 when a finding is high severity, so it can gate a CI job, and
2 when it refuses the diff.

With no configuration the reviewer runs on a scripted model that knows a
few fixed rules. To run it on a real model, set:

```bash
export LLM_PROVIDER=anthropic   # or openai, google, bedrock, ...
export LLM_API_KEY=...
export LLM_MODEL=claude-haiku-5-5
```

## Pieces

| File | What it does |
|---|---|
| `skills/` | Three review skills in the [Agent Skills](https://agentskills.io) format. `sql-safety` bundles a reference file the model can read with `read_skill_file`. |
| `reviewer.go` | Scans the skills (`skill.Scan`), gives the model their catalog (`Set.Prompt`) and the tools that load them (`Set.Tools`), and runs the review. |
| `guards.go` | The two guardrails and the review's JSON shape. |
| `diff.go` | Finds the lines a diff adds, with their numbers in the new file, and lists them after the diff for the model, which then does not have to count lines. |
| `evals.go` | The eval: a rule-based scorer and an LLM judge. |
| `script.go` | The scripted model and judge. |

## Skills

The model starts with each skill's name and description only. It loads
a skill's instructions with `activate_skill` when the diff calls for it:
a diff with no SQL never loads `sql-safety`. To add a check, add a
directory with a `SKILL.md`. `TestSkillsAreValid` checks every skill
against the specification.

## Guardrails

- **Input: `secrets`.** Before the first model call, it scans the added
  lines for AWS keys, private keys, GitHub and Slack tokens, and
  hard-coded secrets. A match ends the review with an error that says
  where the credential is, but not what it is.
  `TestSecretNeverReachesModel` checks that no model is called.
- **Output: `grounded-review`.** Every answer must parse as a review,
  and every finding must name a line the diff adds. A finding about a
  line the model only imagined, or about unchanged code, blocks the
  review. Answers that only call tools pass.

## Evals and replay in CI

`testdata/reviews.json` holds one case per diff in `testdata/diffs/`:
three with a planted problem, and a clean one. Two scorers grade each
review:

- `located`: the planted line is flagged with the right severity, or a
  clean diff gets nothing above low.
- `judge`: an LLM judge grades the review against a reference
  description of the problem.

```bash
go run . -eval      # run the eval set on the configured model
go run . -record    # run it and save every model call to testdata/replay.json
go test .           # replay testdata/replay.json: no model is called
```

The committed `testdata/replay.json` was recorded on `claude-haiku-5-5` (Anthropic).
`-record` saves the fixture only when every case passes.

Record again after you change the prompt, the skills or the model.
