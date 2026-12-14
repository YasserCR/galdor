# Showcases

Small applications that combine several parts of galdor. Each runs
offline on a scripted model, and on a real model when `LLM_PROVIDER`,
`LLM_API_KEY` and `LLM_MODEL` are set.

| Showcase | What it combines |
|---|---|
| [`incident-copilot`](incident-copilot/) | OKF runbooks, ops tools over MCP, tool approvals (terminal and AG-UI), traces, evals replayed in CI. |
| [`trip-planner`](trip-planner/) | A `council` supervisor in one process, a remote agent over A2A in another, one trace across both. |
| [`diff-review`](diff-review/) | Agent Skills, input and output guardrails, evals with an LLM judge replayed in CI. |

`internal/kit` holds what they share: picking the scripted or the live
model, and recording a run's model calls as a replay fixture.
