# incident-copilot

An on-call copilot. Given a production alert, it reads the team's
runbooks, gathers evidence from the ops platform, asks a person before
it changes anything, and writes an incident report.

```
alert ──▶ copilot (ReAct agent)
            ├─ runbooks/          OKF bundle: okf_search, okf_browse, okf_read
            ├─ ops platform       over MCP: get_metrics, list_deploys, search_logs,
            │                     rollback_deploy*, set_feature_flag*, page_team
            └─ person             approves or denies the * tools
```

The ops platform is simulated. Three incidents are scripted into it:

| `-incident` | What happened | What the runbook says to do |
|---|---|---|
| `bad-deploy` | checkout-api deploy v2.31.0 cut the DB pool from 50 to 5 | Roll back to v2.30.4 |
| `payments-outage` | payments-gateway, another team's service, is failing | Page payments, turn on `payments_fallback_queue`, don't roll back |
| `memory-leak` | search-api deploy v5.8.0 caches without a bound | Roll back to v5.7.2 |

## Run it

Run it from this directory:

```bash
go run .                            # asks you to approve the rollback
go run . -yes                       # approves without asking
go run . -incident payments-outage
go run . -incident memory-leak      # answer n to see a denied rollback
```

Each run writes its trace to `traces.db`. Browse it with
`galdor ui --db traces.db`: the run, every model call and every tool
call, with their inputs and outputs.

With no configuration the copilot runs on a scripted model, which
follows the runbooks step by step. To run it on a real model, set:

```bash
export LLM_PROVIDER=openai-responses   # or anthropic, openai, google, bedrock, ...
export LLM_API_KEY=...
export LLM_MODEL=gpt-6-luna
go run .
```

## Pieces

| File | What it does |
|---|---|
| `runbooks/` | The OKF bundle: services, their SLOs and dependencies, and the incident procedures. |
| `ops.go` | The simulated ops platform and its six tools. |
| `copilot.go` | Serves the ops tools over MCP on a loopback port, connects to them with an MCP client, loads the runbooks, and builds the agent. `rollback_deploy` and `set_feature_flag` need approval (`NeedsApproval`). |
| `evals.go` | The eval: three scorers per case. |
| `script.go` | The scripted model and judge. |
| `main.go` | The terminal mode, the AG-UI endpoint, and the eval and record modes. |

To use your own tool server, pass `-ops-mcp http://host:port/`: the
copilot then lists its tools over MCP instead of starting the simulated
platform.

## Approvals from a front end (AG-UI)

```bash
go run . -serve 127.0.0.1:8080
```

This serves the copilot as an AG-UI endpoint at `POST /agent`. When the
copilot asks for a write action, the run finishes with an `interrupt`
outcome that names the tool call. The front end shows it to a person
and starts the next run with the person's answer in `resume`:

```json
{"interruptId": "<id>", "status": "resolved", "payload": {"approved": true}}
```

`"approved": false` or `"status": "cancelled"` denies the call. The
copilot then reports without running it. `TestAGUIApproval` in
`copilot_test.go` drives this exchange the way an AG-UI client does.

## Evals and replay in CI

`testdata/incidents.json` holds one case per incident. Each case says
whether the person approves, and what the outcome must be. Three
scorers grade each case:

- `root_cause`: the report's root cause names the right thing.
- `actions`: every required action ran, and no other write action did.
- `judge`: an LLM judge grades the whole report against a reference.

```bash
go run . -eval      # run the eval set on the configured model
go run . -record    # run it and save every model call to testdata/replay.json
go test .           # replay testdata/replay.json: no model is called
```

The committed `testdata/replay.json` was recorded on `gpt-6-luna` (OpenAI).
`-record` saves the fixture only when every case passes. Each case runs
its own scenario with its own approval decision, without tracing, so
`-eval` and `-record` refuse the other flags.

`go test` serves the recorded model calls back, the judge's included,
so CI checks the whole agent without network access or API keys. Record
again after you change the prompt, the tools, the runbooks or the model:
a request the fixture does not hold fails the test.
