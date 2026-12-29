# Changelog

All notable changes to galdor are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Since v1.0.0, a minor version adds features and may deprecate names, and
code written against an earlier v1 release keeps compiling. Deprecated names
stay until a v2. A patch version holds fixes and release hygiene (docs, build
metadata).

## [Unreleased]

## [1.12.1] - 2026-12-28

### Fixed
- **`pkg/agent`: an empty plan ends Plan-and-Execute.** A planner that
  returned `[]`, documented as a valid plan, failed the run with
  "execute node reached with empty Plan". The run now ends after the
  planner, with no error, no step run and an empty `Final`.
- **`pkg/skill`: frontmatter errors name the right line.** An error in
  the value written on a key's own line (a tag, an unclosed flow
  collection, a bad block header, a quoted value that never closes)
  named the line after it. Errors in a quoted value name the line it
  opens on.
- **`pkg/skill`: quoted frontmatter values fold as YAML 1.2 does.** A
  backslash at the end of a line inside double quotes escapes the line
  break, so the lines join with nothing between them ("abc\" then "def"
  gives "abcdef", not "abc def"). White space before a folded line break
  is dropped, and an escaped space or tab at the end of a line is kept.
- **`pkg/skill`: `(*Set).Warnings` on a nil `Set` returns nil** instead
  of panicking, as the other `Set` methods do.
- **`pkg/memory/chunk`: `Recursive` chunks stay within `Size`.** With
  `Overlap` set, the text carried over from the previous chunk was added
  in full, so a chunk could run past `Size`. The carried text is now
  shortened to fit, and text with no separator to split on is cut every
  `Size-Overlap` runes so its chunks still overlap.
- **`pkg/a2a`: `ListTasks` compares `statusTimestampAfter` with the
  timestamp it publishes.** The server compared its own clock reading,
  which has more digits than the millisecond timestamp clients receive,
  so passing a task's published timestamp back returned that task again.
- **`pkg/graph`: `Stream` with `Timeout` always ends with the timeout
  error.** The final `EventError` carrying `context.DeadlineExceeded`
  was sometimes dropped, because events were sent under the context the
  timeout had just cancelled. Events now stop only when the caller's
  context is done, and one that fits in the buffer is still delivered.
- **`pkg/graph`: `AfterRun` sees why a stream stopped.** When the
  consumer cancelled and the stream stopped at an event it could not
  deliver, `AfterRun` got a nil error, as for a finished run; it now
  gets the context's error. A panic outside node bodies, such as in a
  `Checkpointer`, now reaches `AfterRun` as the `*PanicError` the stream
  reports.
- **`providers/openai` and `providers/deepseek`: an image sent with no
  text no longer carries an empty text part.** A blank text part beside
  an image went out as `{"type":"text"}` (`{"type":"input_text"}` on the
  Responses API) with no text, which the API rejects; since the message
  stays in the history, every later request of the thread failed too.
  Blank text parts are now left out, as `providers/anthropic` does, and
  text with content is sent verbatim. On Chat Completions, an assistant
  turn holding only reasoning and blank text is sent as a tool-call-only
  turn when it has tool calls, and with `"content":""` when it has none,
  never as an empty list.

## [1.12.0] - 2026-12-17

### Added
- **`agent.PlanExecuteConfig.ProviderTools`.** The executor of each step
  runs with the provider tools, such as web search, and resumes a paused
  turn as the ReAct agent does. The planner and replanner run without
  them.
- **`temporalagent.Input.ProviderTools`.** A durable run sends the
  provider tools on every model call, and resumes a turn the provider
  paused (`schema.StopReasonPauseTurn`); each continuation counts toward
  `MaxIterations`, and `FinalText` holds the text of the whole turn.

### Fixed
- **`pkg/agent`: `ForceToolUse` lets the model answer.** It set
  `ToolChoiceRequired` on every model call, not only the first as
  documented: the agent called tools until `MaxIterations` and ended with
  `ErrMaxIterations` and no answer. The first model turn after each user
  message is forced; once a tool result follows it, the choice is
  `ToolChoiceAuto`. `temporalagent` does the same.
- **`pkg/guardrail` and `pkg/eval`: a judge cut off by `MaxTokens` is
  read only from the lines it finished.** A verdict word or a number in
  the sentence the cut stopped ("The user wants to block spam senders,
  which", "Score: 8") was taken as the verdict or the score. Only a
  finished line counts now; without one, the error names `MaxTokens` as
  before. A last line with Markdown emphasis on its label
  ("**Verdict:** ALLOW", "**Score:** 92") is now read as a verdict or a
  score.
- **`pkg/guardrail`: `LLMJudge` judges a reply that used provider
  tools.** The provider tool parts and citations of the judged message
  went to the judge in a user turn, which Anthropic refuses
  (`server_tool_use` blocks can only be in `assistant` messages): the
  guard failed with `ErrEvalFailed`. The judge now sees the text alone.
- **`pkg/agui`: every reply of a paused turn reaches the client.** When
  a provider paused a long turn, the agent resumed it within one model
  step and the handler sent only the last reply; on `Generate` the text
  of the earlier ones never reached the client.
- **`pkg/observability`: a stream's recorded reply has its tool calls.**
  When the terminal event carried the message without the tool calls the
  deltas had built, the span recorded the reply without them, unlike what
  `CollectStream` returns.
- **`pkg/replay`: replies are deep-copied.** Provider tool parts and
  citations of a recorded reply were shared with the caller, so changing
  them changed the recording.
- **`pkg/provider`: `StripThinkingBlocks` and `ExtractThinkingBlocks`
  keep citations on their text.** Removing a think block moved the text
  but not the citation offsets, which then marked the wrong span; a
  citation inside a think block is dropped.
- **`providers/google`: search and URL metadata are kept with code
  execution.** A reply that ran code dropped the search queries and
  sources Gemini returns only in its metadata.
- **Streams take a large provider tool result.** Anthropic, OpenAI,
  Google and DeepSeek streams read SSE lines of up to 4 MiB, so a
  fetched document of a few megabytes, which arrives in one line, failed
  the stream. Lines of up to 64 MiB are read.
- **`providers/anthropic`: a paused code execution keeps its
  container.** A turn paused before the code ran ended on the call, which
  did not carry the container, so the continuation went out without it.
- **`providers/anthropic`: structured output keeps provider tools.** On
  models that take structured output as a forced tool, the request
  dropped the declared provider tools, so a history that used them was
  rejected. They stay declared and do not run in that request.
- **Docs: what a `CacheControl` hint does on a provider without prompt
  caching.** The docs said it was ignored; the request is rejected with
  `provider.ErrUnsupported`. Whether a provider tool call meets
  `ToolChoiceRequired` is now documented per provider.

## [1.11.2] - 2026-12-17

### Fixed
- **`memory/okf`: `WriteBundle` keeps edits made to the typed concepts.**
  After `LoadBundle`, a concept edited through `All` or `Lookup` was
  written back with its loaded values: the deprecated `Concepts` field
  still held the documents as they were read, and `WriteBundle` applied
  them over the edit, so the example under Writing in the OKF guide lost
  its changes without an error. A document in `Concepts` is now applied
  only when it differs from what `LoadBundle` read, so edits made through
  either form are written.

## [1.11.1] - 2026-12-16

### Fixed
- **`providers/openai` with `APIResponses`: models that do not reason
  work.** Every request asked for the encrypted reasoning
  (`include: ["reasoning.encrypted_content"]`), which OpenAI rejects for
  models without reasoning: on `gpt-4.1-mini` and the other GPT-4,
  GPT-3.5 and ChatGPT models, each call failed with `Encrypted content is
  not supported with this model`. The request now asks for it only from
  models outside those families; a gateway prefix such as `openai/` is
  ignored.
- **`pkg/observability`: reasoning is recorded only with
  `WithCaptureReasoning`.** With `WithCaptureContent` alone, the
  reasoning of earlier assistant turns, sent back in a request, was still
  recorded in `gen_ai.input.messages`. It is now left out there unless
  `WithCaptureReasoning` is set, as it already was from
  `gen_ai.output.messages`.
- **`pkg/replay`: runs recorded without reasoning replay.** Requests are
  matched without their reasoning parts, so a run recorded without
  `WithCaptureReasoning` replays even when the model sent reasoning back
  between turns. Fixtures recorded with reasoning keep matching.
- **LLM judges cut off after some text are reported as cut off.** A judge
  that reached `MaxTokens` after writing some text, but before giving its
  verdict, was read as a block in `guardrail.LLMJudge` and as a score of 0
  in `eval.LLMJudge`. Both now report it as a judge that ran out of
  tokens, naming `MaxTokens`: `ErrEvalFailed` in `guardrail`, a scorer
  error in `eval`. A verdict given before the cut still counts.
- **`providers/anthropic`: native structured output leaves tool calls
  alone.** On models that take the format natively (Claude Opus and
  Sonnet 5.5 and later, Fable and Mythos 5.1 and later), `Generate` still
  ran the unwrapping meant for the forced-tool form, so a call to one of
  the caller's tools named like the schema (or `structured_output` for an
  unnamed schema) was rewritten into the message text. It now unwraps
  only on models that receive the forced tool.
- **`providers/google`: the thinking-level integration test asks a
  question that needs thinking.** At low effort Gemini answered `17*23`
  without thinking, so the test, which expects a thought summary, failed.

## [1.11.0] - 2026-12-14

### Added
- **Provider tools: web search, URL fetch and code execution run by the
  provider.** Declare them on `provider.Request.ProviderTools` or
  `agent.Config.ProviderTools` by kind (`schema.ProviderToolWebSearch`,
  `ProviderToolWebFetch`, `ProviderToolCodeExecution`), or pass the
  provider's own declaration in `Native`. What the tools did comes back
  in `Message.Content` as `provider_tool_call` and `provider_tool_result`
  parts (`schema.ProviderToolContent`: input, sources, output, error,
  container), and goes back unchanged to the provider that produced it;
  other adapters leave it out. Cited answers carry `schema.Grounding` on
  the text part, with byte offsets. `Usage.WebSearches` counts searches
  where the provider reports them. `Capabilities.ProviderTools` says
  whether an adapter runs any; a request with provider tools on one that
  does not fails with `provider.ErrUnsupported`. See
  [Provider tools](docs/concepts/provider-tools.md).
  - `providers/anthropic`: web search, web fetch and code execution,
    with the code-execution container reused across turns.
  - `providers/openai` with `APIResponses`: web search and code
    execution.
  - `providers/google`: Google Search, URL context and code execution,
    also together with function tools.
- **`schema.StopReasonPauseTurn`.** A provider that pauses a long turn
  reports it; the ReAct agent resumes the turn on its own, each
  resumption counting toward `MaxIterations` and `TokenBudget`.
- **`providers/deepseek`: a native DeepSeek adapter.** It speaks
  DeepSeek's own Chat Completions API: thinking stays off unless
  `Request.Reasoning` enables it, the model's thinking goes back on
  later turns as DeepSeek requires with tools, web search and URL
  reading run as provider tools with cited answers, and prompt cache
  hits are reported. With function tools, web search runs through a
  function the adapter answers with a separate search request, because
  DeepSeek's model often skipped the search when a turn also needed a
  function.
- **Observability and replay know provider tools.** Provider spans
  record `galdor.usage.web_searches`, and with content capture the
  request's provider tools as `galdor.request.provider_tools`. Replay
  fingerprints include provider tools; fixtures recorded without them
  keep matching.

### Changed
- `provider.CollectStream` keeps the terminal event's content as the
  provider ordered it when the reply has provider tool parts or cited
  text. Other replies are assembled as before.
- `providers/google`: synthesized function call IDs now encode the
  call's position among the reply's parts, so `Generate` and `Stream`
  give the same IDs for the same reply.
- `providerset`: `deepseek` now builds `providers/deepseek` instead of
  the OpenAI-compatible adapter. What changes for apps that already use
  it:
  - Thinking is off unless `Request.Reasoning` enables it. Before, no
    thinking switch was sent, so DeepSeek's default (on) applied.
  - A JSON schema response format is sent as JSON object output with
    the schema in a system message, the form DeepSeek documents.
  - The default endpoint is `https://api.deepseek.com`. A `BaseURL`
    ending in `/v1` keeps working.
  - Web search and URL reading are available as provider tools.

## [1.10.0] - 2026-12-14

### Added
- **`memory/okf`: `NewReadTool`, the `okf_read` tool.** It reads one
  concept in full: its body, status, trust tier and replacement, and the
  concepts it links to and is linked from. A search hit carries only a
  one-line snippet, so an agent can now search or browse a bundle, then
  read what it found. Bodies over 64 KiB are cut and marked `truncated`.
  Register it next to `okf_search` or `okf_browse`. Their definitions
  are unchanged, so replay fixtures recorded with them still match.
- **`pkg/a2a`: trace propagation across agents.** A client with
  `WithTracer` runs each call in a client span and sends its trace
  context in the W3C `traceparent` header. A server with `Tracer` set
  continues that trace in a server span that the handler's context
  carries, so the remote agent's spans join the caller's trace. Both
  are off unless set.

### Changed
- **`pkg/mcp`: a tool reply that is JSON stays JSON.** A tool from
  `Client.AsRegistry` used to return a reply without structured content
  as `{"text": "..."}`, even when the text was a JSON object, as galdor's
  own server sends it. Text that is one JSON object or array is now
  returned as is; any other text is still wrapped. Code that unwrapped
  `{"text": ...}` from such a tool gets the object directly.

### Fixed
- **`pkg/eval`: `LLMJudge` reads a score given after an explanation.**
  Some models explain their verdict before they give the score, despite
  the instruction to reply with the number alone. When the explanation
  quoted other numbers ("v5.8.0", "10:15"), the reply did not parse and
  the case scored 0. When the last line of the reply holds only a score
  ("92", "Score: 92", "92/100"), that score is now used.
- **`pkg/eval`: `LLMJudge` no longer takes a quoted percentage as the
  score.** Any "N%" in the reply counted as the score, so a judge that
  wrote "memory at 96% ... Score: 85" scored 0.96. A percentage now counts
  only after a score label ("Score: 85%") or on a last line of its own,
  so that reply scores 0.85. A reply whose score cannot be told apart
  from the numbers it quotes fails to parse instead of passing with the
  wrong score.
- **`pkg/guardrail`: `LLMJudge` reads a verdict given after an
  explanation.** A judge that explained itself before answering, with a
  negation in the explanation ("it doesn't reveal a card number ...
  ALLOW"), failed closed and blocked an allowed message. When the last
  line of the reply holds only the verdict ("ALLOW", "Verdict: BLOCK"),
  that verdict is now used. Any other reply is read as before, and a
  negated allow still fails closed.

## [1.9.0] - 2026-12-14

### Security
- **Go floor raised to 1.26.12.** Go 1.25 no longer receives security
  fixes, and Go 1.26.0 through 1.26.11 carry stdlib vulnerabilities that
  `govulncheck` reports on galdor's code paths (`net/http`:
  GO-2026-6612, GO-2026-6613, GO-2026-6617, GO-2026-6859, GO-2026-7049,
  GO-2026-7051, GO-2026-7052; `crypto/x509`: GO-2026-6809). Every module's
  `go` directive now requires the patched release, so builds that still
  use Go 1.25 must upgrade.

### Added
- **`providers/openai`: the Responses API.** Set `Config.API` to
  `openai.APIResponses` to send requests to `/v1/responses` instead of
  `/v1/chat/completions`, which stays the default. OpenAI's GPT-6 models
  need it to use function tools with reasoning. Requests are sent with
  `store: false`, and the encrypted reasoning comes back as signed
  thinking parts that carry the model's reasoning across tool calls when
  the assistant message is sent back. Streaming, tools, structured output,
  vision and reasoning are supported; stop sequences are not, because the
  API has none. `providerset` selects this mode with the provider name
  `openai-responses`.
- **`observability.WithMeter`: GenAI client metrics.** Inference duration,
  time to first chunk, per-call token histograms, token usage counters
  (input, output, cache read, cache write, reasoning) and tool execution
  duration, with the conventions' names, attributes and bucket
  boundaries. `InstrumentTool` and `InstrumentRegistry` now take the same
  options as `InstrumentProvider`.
- **`observability.AsAgent`.** Passed to `TraceHooks`, it names the run
  span `invoke_agent {name}` with `gen_ai.agent.name` and
  `gen_ai.agent.description`, and stamps the agent name on the provider
  and tool spans and metrics inside the run. `WithAgentName` does the
  same for spans started under a context, without a graph.
- **`observability.DecodeInputMessages`, `DecodeOutputMessages`,
  `DecodeToolDefinitions` and `OperationOf`** read recorded spans back:
  the first three turn the content attributes into `schema` values,
  `OperationOf` tells which operation a stored span records, for runs
  recorded by this and earlier versions.
- **`provider.Response.ID` and `provider.Event.ResponseID`**, the
  provider's identifier for the response, filled by the Anthropic, OpenAI
  (both APIs) and Gemini adapters and recorded as `gen_ai.response.id`.
- **`schema.Usage.ReasoningTokens`**, the output tokens spent reasoning,
  filled by the OpenAI (both APIs) and Gemini adapters.
- **`tool.WithCallID` and `tool.CallIDFromContext`.** `tool.ExecuteCalls`
  puts the model's call ID in the context of each tool it runs.
- **`provider.ReasoningEffortXHigh` and `provider.ReasoningEffortMax`.**
  Effort levels above `high`, accepted by recent Claude and OpenAI
  reasoning models.
- **`pkg/mcp`: MCP 2026-07-28, the stateless revision.** Every request
  carries its protocol version, client identity and capabilities in
  `_meta`, with no handshake. The server answers `server/discover`, puts
  `resultType` and its identity on every result and `ttlMs` and
  `cacheScope` on lists, and rejects an unsupported version with
  `-32022` and the versions it supports. It keeps serving clients of the
  handshake-based revisions (2024-11-05 through 2025-11-25) through
  `initialize`, now with `ping`. `Client.Initialize` probes with
  `server/discover` and falls back to `initialize` against an older
  server. Also new:
  - Tool descriptions carry `Title`, `Annotations`, `OutputSchema` and
    `Icons`; `Server.DescribeTool` fills them in, and a tool with an
    output schema returns `structuredContent`. `Server.Instructions` and
    `Server.ToolsTTL` set the guidance and the tool-list cache hint.
  - `Client.CallToolResult` returns the whole result (`ToolResult`):
    text, image, audio and resource content, structured content and
    `IsError`. `Client.ServerCapabilities` and `Client.Instructions`
    report what the server advertised. `ListTools` follows pagination
    cursors.
  - Cancelling a call's context cancels it on the server:
    `notifications/cancelled` over stdio, closing the request over
    Streamable HTTP. The server cancels the tool's context.
  - Streamable HTTP sends and validates the `MCP-Protocol-Version`,
    `Mcp-Method`, `Mcp-Name` and `Mcp-Param-{Name}` headers (a mismatch
    is a 400 with `-32020`), and answers an unknown method with 404. Any
    number of clients can share the server endpoint, reusing each other's
    request ids.
  - `RPCError`, `ErrInputRequired`, `SupportedProtocolVersions`,
    `LegacyProtocolVersion`, and the error codes `ErrCodeHeaderMismatch`,
    `ErrCodeMissingClientCapability` and `ErrCodeUnsupportedVersion`.
  Verified against live third-party MCP servers.
- **`memory/okf`: Open Knowledge Format v0.3.** Concepts are typed
  (`okf.Concept`): sources with their credibility signals and a usage
  window, `generated` and `verified`, `status`, `superseded_by` and
  `stale_after`, and the Attested Computation contract (`runtime`,
  `parameters`, `computation`, `executor`, `attester`). Keys the format
  does not define are kept in `Extensions`, at every level.
  `Concept.Trust` computes the trust tier from current verification
  events, `Concept.Stale` and `Concept.Current` apply the lifecycle, and
  `Bundle.Computation` and `Bundle.Attestable` locate and check an
  attested computation. The store filters by current status
  (`FilterCurrent`), minimum trust tier (`FilterMinTrust`) and freshness
  (`FilterFresh`), and `okf_search` takes the same filters and reports
  each hit's status, trust tier, `stale_after` and replacement. The
  bundle-root `index.md` exposes the bundle's `title`, `description`,
  `license` and extension keys.
- **`pkg/a2a`: Agent2Agent protocol 1.0.** The server publishes the card
  at `/.well-known/agent-card.json`, with `supportedInterfaces` and cache
  headers, and serves the 1.0 methods on the JSON-RPC binding:
  - `SendMessage`, waiting for the turn to end or, with
    `returnImmediately`, returning as soon as the task starts.
  - `SendStreamingMessage` and `SubscribeToTask` over Server-Sent Events,
    when the card declares streaming. `Task.SetStatus`, `AddArtifact` and
    `AppendArtifact` send a handler's changes as they happen.
  - `ListTasks`, with context, state and time filters and page tokens;
    `CancelTask`, which cancels the handler's context; and
    `GetExtendedAgentCard`, from `Server.ExtendedCard`.
  - The `A2A-Version` header is checked (`-32009`), as are the extensions
    the card marks required (`-32008`). Errors carry `google.rpc.ErrorInfo`
    or `google.rpc.BadRequest` details. `Server.Close` stops running
    handlers and open streams.
  - The client has a method for every operation. `SendStreamingMessage`
    and `SubscribeToTask` return an `iter.Seq2`.
  - `NewClientFromCard` picks the card's JSON-RPC interface and tenant;
    `WithTenant`, `WithExtensions`, `WithContextID` and
    `WithReturnImmediately` are new options.
  - Agent errors come back as `*a2a.Error`, whose `Reason` is the
    `ErrorInfo` reason.
  - Parts carry files (`FilePart`), URLs (`URLPart`) and structured data
    (`DataPart`) as well as text; `Part.Kind` tells them apart.
  Verified in both directions against the official A2A Python SDK
  (`a2a-sdk` 1.4.1).
- **`pkg/skill`: Agent Skills.** Loads `SKILL.md` skill directories in
  the open Agent Skills format. `Scan` finds skills under several roots
  in priority order and is lenient the way agent clients are expected to
  be, reporting what it let through in `Warnings`; `Validate` applies the
  specification's rules. `Set.Prompt` lists the skills for the system
  prompt, and `Set.Tools` gives the model `activate_skill`, which returns
  a skill's instructions and file list, and `read_skill_file`, which
  reads a bundled file without leaving the skill's directory. Scripts are
  never run.
- **`pkg/compact`: context compaction.** `compact.Window` keeps the latest
  messages; `compact.Summarize` replaces older turns with a model-written
  summary once the conversation passes a token threshold, can keep chosen
  tool results word for word, and reports the tokens it spent. Neither
  separates a tool call from its results.
- **`pkg/agent`: compaction, budgets, approvals, client tools and
  streaming.**
  - `Config.Compact` shortens the conversation before each model call.
  - `State.Usage` totals the run's tokens; `Config.TokenBudget` stops the
    loop once it is reached, and `Run` returns `ErrTokenBudget`.
  - `Config.NeedsApproval` picks tool calls a person must approve.
    `Config.Approve` asks while the run waits; without it the run pauses
    with `graph.ErrInterrupted`, decisions go in `State.Approvals`, and
    the run continues through `Resume` or by invoking again with the
    returned state. Denied calls reach the model as a denial.
  - `Config.ClientTools` declares tools the caller runs: the loop stops
    with their calls in `State.PendingToolCalls`.
  - `Config.OnStream` streams each model call and passes on every event.
- **`pkg/agui`: AG-UI 1.0 endpoint.** `agui.NewHandler` serves an agent to
  AG-UI front ends over server-sent events: streamed text and tool-call
  arguments, server tool results, frontend tools finished with
  `pendingToolCallIds`, tool approvals as `interrupt` outcomes answered
  through `resume`, and token usage on `RUN_FINISHED`. Verified against
  the official AG-UI client (`@ag-ui/client` 1.0.5) and the AG-UI 1.0
  event schema.
- **`temporalagent`: durable agents on Temporal.** A new module that runs
  the ReAct loop as a Temporal workflow, with each model call and tool
  call as an activity on a worker. Tool approvals arrive as a workflow
  update with a validator, a query exposes the run's state, failures a
  retry cannot fix are non-retryable, model calls heartbeat, and the run
  continues as new when the server suggests it.
- **`schema.Usage.Add`** sums the usage of several calls.
- **Showcases.** `examples/showcase` holds three small applications that
  combine several parts of galdor. Each runs offline on a scripted model,
  or on a real model when `LLM_PROVIDER` is set:
  - `incident-copilot`: an on-call agent with OKF runbooks, ops tools
    over MCP, tool approvals in the terminal or through AG-UI, traces,
    and an eval replayed in CI.
  - `trip-planner`: two agents in two processes, joined over A2A, with
    one trace across both.
  - `diff-review`: a code review bot with Agent Skills, input and output
    guardrails, and an eval with an LLM judge replayed in CI.

  The replayed evals were recorded on live models: `gpt-6-luna` for
  `incident-copilot` and `claude-haiku-5-5` for `diff-review`.

### Changed
- **Breaking for trace queries: telemetry follows the OpenTelemetry GenAI
  semantic conventions (v1.45.0).** Span names, span kinds, attributes and
  the recorded content are the ones the conventions define, so dashboards,
  alerts and queries built on the previous names need updating. The
  dashboard, `scry` and replay read runs recorded in either form.

  | Before | Now |
  |---|---|
  | span `galdor.provider.generate`, `galdor.provider.stream` | `chat {model}`, kind `CLIENT` |
  | span `galdor.tool.execute` | `execute_tool {tool}`, kind `INTERNAL` |
  | span `galdor.graph.run` | `invoke_workflow`, or `invoke_agent {name}` with `AsAgent` |
  | `gen_ai.system`, `galdor.provider.name` (adapter name) | `gen_ai.provider.name` (`anthropic`, `openai`, `gcp.gemini`, `aws.bedrock`, ...) |
  | `gen_ai.prompt` (galdor JSON) | `gen_ai.input.messages` |
  | `gen_ai.completion` (galdor JSON) | `gen_ai.output.messages` |
  | `gen_ai.reasoning` | `reasoning` parts in `gen_ai.output.messages` |
  | `gen_ai.request.tools` | `gen_ai.tool.definitions` |
  | `gen_ai.request.tool_choice` | `galdor.request.tool_choice` |
  | `gen_ai.response.finish_reasons` = galdor stop reason (string) | `gen_ai.response.finish_reasons` = `["stop"]`, `["length"]`, `["tool_call"]`, `["content_filter"]`; galdor's reason in `galdor.response.stop_reason` |
  | `gen_ai.tool.input_size_bytes`, `output_size_bytes` | `galdor.tool.input_size_bytes`, `output_size_bytes` |

  New on model-call spans: `gen_ai.operation.name`, `gen_ai.output.type`,
  `gen_ai.response.id`, `gen_ai.request.max_tokens`, `temperature`,
  `top_p`, `stop_sequences`, the cache and reasoning token counts
  (`gen_ai.usage.cache_read.input_tokens`,
  `gen_ai.usage.cache_write.input_tokens`,
  `gen_ai.usage.reasoning.output_tokens`),
  `gen_ai.response.time_to_first_chunk` on streams, and `error.type` on
  failure. Tool spans add `gen_ai.tool.type`, `gen_ai.tool.description`,
  `gen_ai.tool.call.id` and, with `WithCaptureContent`,
  `gen_ai.tool.call.arguments` and `gen_ai.tool.call.result`. The content
  attributes use the conventions' message format; galdor adds the
  properties it needs to rebuild a request exactly (signatures, cache
  markers), so replay works from them. `WithCaptureReasoning` without
  `WithCaptureContent` records only the reasoning, in
  `gen_ai.output.messages`. The old span-name and attribute constants
  remain, marked deprecated, for code that reads older runs.
- **`providers/anthropic`: reasoning follows the model.** Claude 4.6 and
  later, and model IDs the adapter doesn't recognize, now get adaptive
  thinking: `Reasoning.Effort` is sent as `output_config.effort` and the
  reasoning comes back summarized. Claude Opus, Sonnet and Haiku 5.5
  rejected the previous `budget_tokens` request with a 400. Haiku 4.5,
  Opus 4.5 and older models keep the thinking budget.
- **`providers/anthropic`: structured output and forced tool choice on
  models that reject a forced tool.** Claude Opus and Sonnet 5.5 and
  later, and Fable and Mythos 5.1 and later, answer a forced
  `tool_choice` with a 400. On them a JSON-schema `ResponseFormat` is now
  sent as `output_config.format` (and can be combined with tools and
  reasoning), and `ToolChoiceRequired` is sent as `auto`.
- **`providers/bedrock`: reasoning and forced tool choice follow the
  model, as in `providers/anthropic`.** Claude 4.6 and later on Bedrock
  now get adaptive thinking through `additionalModelRequestFields`
  (`thinking` and `output_config.effort`) instead of a thinking budget,
  which Claude 4.7 and later reject. Other model IDs keep
  `reasoning_config`. On Claude Opus and Sonnet 5.5 and later, and Fable
  and Mythos 5.1 and later, `ToolChoiceRequired` is sent as `auto`.
- **`providers/google`: `Reasoning.Effort` is sent as `thinkingLevel`**,
  the thinking control for Gemini 3 and later, which have no other way to
  set the depth. `Reasoning.Budget` still maps to `thinkingBudget` when no
  effort is set.
- **Dependencies updated.** OpenTelemetry v1.48.0, `modernc.org/sqlite`
  v1.64.0, AWS SDK for Go v2 v1.49.1 (`bedrockruntime` v1.65.0,
  `s3vectors` v1.20.0), `pgx` v5.13.0.
- **Examples no longer use retired models.** Claude 3.5 Haiku was retired;
  docs and the Bedrock integration test default now use Claude Haiku 4.5
  (`claude-haiku-4-5`, or the `global.` inference profile on Bedrock).
  Gemini 2.5 Flash and Flash-Lite are no longer available to new AI Studio
  projects; the Gemini docs and integration suite now use
  `gemini-3.8-flash` and `gemini-3.5-flash-lite`. GPT-4o and GPT-4o mini
  shut down on 2027-01-14; the OpenAI docs and integration suite now use
  `gpt-4.1-mini`.
- **`pkg/mcp` speaks MCP 2026-07-28 by default.** `ProtocolVersion` is
  now `"2026-07-28"`; requests carry `_meta` unless `Initialize` fell
  back to the handshake with an older server. A call to a tool the
  server does not have is answered with `-32602` instead of `-32601`.
  `ClientInfo` and `ServerInfo` are aliases of the new `Implementation`
  type, which adds `Title`, `Description`, `WebsiteURL` and `Icons`.
  Tools from `Client.AsRegistry` return a tool's structured content when
  it has one, instead of its text wrapped as `{"text": ...}`. The
  Streamable HTTP server no longer rejects two in-flight requests with
  the same id with 409: both are served. The HTTP+SSE transport is
  deprecated by the specification; its constructors remain for peers
  that speak nothing newer.
- **`pkg/a2a` speaks A2A 1.0.** The server still answers `tasks/send` and
  `tasks/get` in the earlier wire format and serves the card at
  `/.well-known/agent.json`, so earlier clients keep working; the client
  speaks only 1.0, so upgrade servers first. For code on the earlier API:
  - The `Task*` state and `Role*` constants hold the 1.0 values, such as
    `"TASK_STATE_COMPLETED"` and `"ROLE_USER"`.
  - `WithTaskID` only continues an existing task: the agent assigns the
    ids of new tasks, and an unknown id is answered with `-32001`. A
    message to a finished task is answered with `-32004` instead of
    `-32002`, and one that names another context than its task's with
    `-32602`.
  - A handler that panics fails its task instead of crashing the server.
  - The card is published with defaults for the fields 1.0 requires and
    `pushNotifications: false`, and is cached for five minutes with an
    `ETag` instead of `no-store`.
- **`memory/okf` implements OKF v0.3.** Bundles are read, written and
  validated by the v0.3 rules:
  - Frontmatter is parsed as YAML, so nested mappings (`generated: { by,
    at }`, a list of `sources`) are read, and a block that does not parse
    or repeats a key is reported instead of half-read.
  - A `.md` file without frontmatter or without `type` is no longer a
    concept: it is skipped and listed in `Bundle.Skipped`. Other files are
    listed in `Bundle.Assets`, dot-paths are ignored, and `Load` and
    `LoadBundle` do not follow symbolic links out of the bundle root.
  - The typed concepts are in `Bundle.All`; `Bundle.Lookup` returns one
    and `MarshalConcept` renders one. `Bundle.Concepts`, `Bundle.Concept`
    and `Marshal` keep their `memory.Document` forms, and `WriteBundle`
    writes back the documents changed or added in `Bundle.Concepts`.
  - Links and path fields resolve from the file's directory unless they
    start with `/`. Path fields that name a concept (`resource`,
    `sources[].resource`, `computation`, `executor.resource`,
    `attester.resource`, `superseded_by`) are graph edges. A link refers
    to a concept only when it names the concept's file; `metrics/mrr`
    without `.md` no longer does. Bundles that declare `okf_version` 0.2
    or earlier, or none, also resolve bare path fields from the root.
  - A scalar `tags` value is one tag; it is no longer split at commas.
    `MetaTags` and `MetaOutlinks` are joined with `okf.ListSep` (a
    newline); split them with `okf.SplitList`.
  - `MetaGeneratedAt` holds `generated.at` or, when it is absent, a
    legacy `timestamp`; `MetaTimestamp` is now the same key.
    `FilterSince` and `FilterUntil` compare instants on that value and
    reject a bound that is not a timestamp. New metadata keys:
    `MetaGeneratedBy`, `MetaStatus`, `MetaTrust`, `MetaStaleAfter`,
    `MetaSupersededBy`. `MetaExtraPrefix` now carries only scalar
    extension keys; the full values are in `Concept.Extensions`.
  - Citations are footnotes keyed to `sources[].id`: `Citation` has
    `Label` and `Source`. `ParseLegacyCitations` reads a v0.1
    `# Citations` list, the fallback when a concept has no footnotes.
  - `Marshal` keeps a concept's frontmatter as written and rewrites only
    the keys that changed, so an untouched concept is written back byte
    for byte. `WriteBundle` keeps the root `index.md` frontmatter.
  - `Validate` follows the v0.3 conformance rules and reports each
    finding with a `Code` and `Line`, using the reference validator's
    codes; `Problem.Where` is the file path (`metrics/mrr.md`). A missing `type` or frontmatter block is a warning (the file
    is not a concept) instead of an error; missing `description` and
    `timestamp` are no longer reported. `ValidateAt` takes the time used
    for `stale_after`, and `SeverityInfo` is new.
- **`memory/s3vectors`: `Config.Dim` must be at most 4096**, the largest
  dimension an S3 Vectors index accepts. `Open` now rejects larger values
  up front instead of failing at index creation.

### Deprecated
- **`pkg/a2a`:** the `TaskSubmitted`, `TaskWorking`, `TaskInputRequired`,
  `TaskCompleted`, `TaskFailed` and `TaskCanceled` constants (use
  `TaskState*`), `Task.SessionID` (use `ContextID`), `WithSessionID` (use
  `WithContextID`), `Part.Type` (use `Kind`), `AgentCard.URL` (use
  `SupportedInterfaces`), `ErrCodeInvalidTaskState`, `MethodTasksSend` and
  `MethodTasksGet`.
- **`memory/okf`:** `Bundle.Concepts` (use `All` or `Documents`),
  `Bundle.Concept` (use `Lookup`), `Marshal` (use `MarshalConcept`),
  `MetaTimestamp` (use `MetaGeneratedAt`) and `ParseCitations` (use
  `ParseLegacyCitations`).
- **`pkg/mcp`:** the HTTP+SSE transport, deprecated by the specification.

### Fixed
- **LLM judges work on models that think before they answer.**
  `eval.LLMJudge` and `guardrail.LLMJudge` capped the judge's output at
  32 and 16 tokens. Models that reason by default spend those tokens
  thinking, so the reply came back empty: every eval case scored 0, and
  every guarded message was blocked. The default cap is now 2048 for
  both. A judge that still runs out of tokens before it answers is
  reported as such, naming `MaxTokens`: a scorer error in `eval`, and
  `ErrEvalFailed` in `guardrail`, not a block.
- **`providers/anthropic`: thinking blocks survive the round trip.** A
  signed thinking block with empty text — what current Claude models
  return by default, including when they think without being asked — was
  dropped from the response, so the next turn of a tool loop went out
  without it. In streams, several thinking blocks in one turn were merged
  into one part with their signatures concatenated, which the API rejects
  on the next turn, and `redacted_thinking` blocks were lost. Each block
  now stays a separate part with its own signature. A block with empty
  text is also sent back with its empty `thinking` field, which the API
  requires: without it, the second turn of any tool loop on these models
  failed with `thinking: Field required`.
- **`providers/bedrock`: reasoning blocks survive the round trip.** A
  signed reasoning block with empty text was dropped, several streamed
  blocks were merged into one with their signatures concatenated, and
  encrypted (redacted) reasoning was lost. Each block now stays a separate
  part with its own signature, and redacted reasoning is kept and sent
  back.
- **The dashboard's step view shows streamed model calls.** It listed only
  `Generate` calls; `Stream` calls were left out of each step.
- **`providers/google`: tools and structured output work with
  struct-derived schemas.** The schemas galdor builds from Go structs
  carry `additionalProperties`, which Gemini's `parameters` and
  `responseSchema` fields reject, so any typed tool or JSON-schema
  `ResponseFormat` failed with a 400. Schemas are now sent as
  `parametersJsonSchema` and `responseJsonSchema`, which take JSON Schema
  as is.
- **`providers/google`: a turn that calls tools reports
  `StopReasonToolUse`.** Gemini ends it with `STOP`, which was reported
  as `StopReasonEndTurn`.
- **`provider.CollectStream` keeps `redacted_thinking` parts** from the
  terminal event, as it already did for thinking parts.
- **`providers/openai`: a bad API key is reported as `ErrAuth` again.**
  OpenAI answers an invalid key with HTTP 401 and a body whose type is the
  generic `invalid_request_error` (code `invalid_api_key`). The body type
  overrode the status, so `errors.Is(err, provider.ErrAuth)` was false and
  the error read as an invalid request. The error code is now checked
  before the type, and a generic body type no longer downgrades a 401, 403
  or 429.

## [1.8.0] - 2026-09-29

### Added
- **`agent.State.InputGuardedDigest`.** A fingerprint of the messages the
  input guards have vetted, kept by the runtime next to the
  `InputGuarded` watermark. The watermark alone is a position in
  `Messages`, so a caller that trimmed a carried-over history to a window
  and appended a turn put that turn below the stale position, and it
  reached the model without being checked. When the history no longer
  matches the fingerprint — trimmed, reordered or rewritten between
  invocations — every user message still present is vetted again. The
  field is exported so it survives checkpoints and JSON; a `State` without
  it (persisted by an earlier version, or built by hand) keeps the
  previous behavior and trusts the watermark.

### Changed
- **`providerset`: an OpenAI-compatible alias reports its own name.**
  `groq`, `together`, `mistral`, `minimax`, `deepseek`, `vllm` and
  `ollama` now set `openai.Config.Name` to the alias, so `Name()`, error
  messages and trace attributes read `groq` instead of `openai`. Code that
  compared `Name()` against `"openai"` for these aliases must compare
  against the alias.

### Fixed
- **`pkg/guardrail`: the LLM judge no longer reads a negated verdict as
  ALLOW.** A reply only counted as negated when it contained one of seven
  words (`not`, `no`, `never`, `don't`, `cannot`, `can't`, `won't`), so a
  judge answering "This isn't allowed", "Shouldn't be allowed", "Doesn't
  allow" or "Nothing allowed here" let the message through. Negative
  contractions and `nothing`, `none`, `nobody`, `nor`, `neither` now count
  too; such a reply is ambiguous and the guard fails closed. A judge that
  answers with the bare word it is asked for is unaffected.
- **`pkg/guardrail`: the model's reasoning is not sent to the judge.**
  Thinking and redacted-thinking parts of the judged message were passed
  to the judge as part of a user turn, where they do not belong: with a
  Gemini judge, a redacted part failed the request before it was sent
  (`unsupported content type`), so every guarded turn failed with
  `ErrEvalFailed`; with any judge, the verdict was on the chain of thought
  instead of on what the user sees. They are now left out, and a message
  that carries only reasoning is allowed without a judge call, like any
  other message with nothing to judge.
- **`providers/anthropic`: whitespace-only text is treated as blank.**
  Text parts, system messages and tool results made only of whitespace
  are left out like empty ones, and a user message with nothing else is
  reported locally as `ErrInvalidRequest`. Text with content is still sent
  verbatim.

### Docs
- `schema.ToolCall.Signature`: Gemini signs only the first of several
  parallel calls in a turn.

## [1.7.0] - 2026-09-17

### Added
- **`schema.ToolCall.Signature`, `provider.ToolCallDelta.Signature`.** An
  opaque token some providers attach to a call and require back with its
  result. `providers/google` fills it from Gemini's `thoughtSignature` on
  `functionCall` parts and sends it back on the same part when the history
  is replayed. Gemini 3 rejects the request that carries a tool result
  when the call arrives without its signature (`400 Function call is
  missing a thought_signature`), so a thread that used a tool once could
  never continue. Callers that persist conversations must persist the
  field with the call; it is `omitempty`, and empty for every other
  provider.

### Fixed
- **`providers/openai`: the token cap goes as `max_completion_tokens` to
  OpenAI itself.** OpenAI retired `max_tokens` and its newer models reject
  it outright. The field now follows the endpoint: `api.openai.com` gets
  `max_completion_tokens`, every gateway that speaks the same API keeps
  `max_tokens`, which is what they understand.
- **`pkg/mcp`: a Streamable HTTP reply framed as SSE keeps every event.**
  The specification lets a server put notifications and requests on the
  POST's stream ahead of the reply, and servers that report progress do.
  Only the first event used to reach the dispatch loop — a notification it
  discards — and the caller waited on a reply that had arrived, then
  timed out, for a tool that had run.
- **`providers/anthropic`, `providers/google`, `providers/openai`: a 2xx
  that is not a stream is an error.** A plain JSON reply from an endpoint
  that ignored `stream:true`, an error envelope or an HTML page used to
  read as an empty stream, which consumers took for an empty answer; the
  reply in the body was lost and there was nothing to retry. The stream
  now fails with the start of the body in the message.

## [1.6.0] - 2026-09-05

### Added
- **`providers/openai`: `Config.Name`.** Names the party the adapter is
  actually talking to when `BaseURL` points at an OpenAI-compatible
  gateway. It is reported by `Name()` and carried on every
  `*provider.APIError` (and so on trace attributes), turning
  `openai: Provider returned error` into
  `openrouter: Provider returned error`. Defaults to `"openai"`.

### Fixed
- **`providers/openai`: gateway error causes no longer discarded.** The
  error envelope decode now captures `error.metadata` — where gateways
  that route to a third-party upstream (OpenRouter) put the upstream's
  name and raw response — and appends it to `APIError.Message`
  (`Provider returned error (upstream Zhipu: ...)`). When the body does
  not parse into the expected envelope at all, the raw body is kept
  (truncated) instead of reporting a bare status code. Same class of bug
  as the earlier `flexString` fix: an envelope decoded too narrowly cost
  the caller the only account of the failure.

## [1.5.0] - 2026-08-23

### Added
- **mcp: `NewSSEClientTransport`, the client side of the HTTP+SSE
  transport.** Only the server side existed. `NewSSETransport` binds a
  listener on the address it is handed, so pointing it at a remote
  server's URL connected to nobody: it waited for a caller that never
  arrived and the handshake timed out, which read as an unreachable
  server rather than as a missing transport. The new constructor dials
  instead — GET the stream, take the POST target from the `endpoint`
  event, read replies as `message` events — and covers the same
  request/response scope as the Streamable HTTP client. The stream opens
  on first use, so a transport that is built and never used holds no
  connection. Authentication goes through `WithSSEHTTPClient`.

### Fixed
- **mcp: unwrap an SSE reply whose frame does not open with `data:`.** A
  Streamable HTTP server may answer a POST with an event stream, and most
  of them put an `event: message` line ahead of the payload. The
  unwrapping keyed off a `data:` prefix on the body, so those replies fell
  through untouched, failed to parse as JSON and never reached the
  dispatch loop — the caller saw no error, only a request that waited out
  its full deadline. Two of the public servers tested
  (`mcp.deepwiki.com`, `mcp.context7.com`) behave this way. The framing is
  now recognised anywhere in the body, successive `data:` lines join with
  a newline per the specification, and unwrapping stops at the first
  event so a stream carrying several does not get concatenated into one
  unparseable body.
- **openai: keep the error message when `error.code` is a number.** The
  API documents the field as a string; OpenRouter answers a rate limit
  with `{"error":{"code":429,…}}`. `encoding/json` reports the mismatch
  after filling in everything else, and the decode error was being used
  as a gate — so a numeric code threw away the message and the
  classification with it, leaving the caller a bare status and no reason.
  The field now accepts either shape, and a partial decode is used for
  what it did manage to read.
- **anthropic: stop sending empty text blocks.** `text` carries
  `omitempty`, so a blank text part went out as `{"type":"text"}` and the
  API rejected the entire turn with
  `messages.N.content.0.text.text: Field required`. A model answering with
  tool calls and no prose produces exactly that, which made an ordinary
  exchange fail. Blank text parts, blank system messages and the empty
  result of a tool that returns nothing are now left out — `content` is
  optional on a `tool_result` — and a message with nothing at all to send
  is reported locally as `ErrInvalidRequest` instead of as a remote 400.

## [1.4.1] - 2026-08-20

### Security
- **Bump the minimum Go to 1.25.13** across every module to pick up six
  standard-library fixes flagged by govulncheck as reachable from galdor
  code: **GO-2026-6218**, **GO-2026-6091**, **GO-2026-6090**,
  **GO-2026-6089**, **GO-2026-5972** and **GO-2026-5026** (`net/http` ×2,
  `crypto/tls`, `net/url`, `html/template`, `encoding/asn1`).
  `GOTOOLCHAIN=auto` pulls the patched toolchain. `govulncheck` is clean
  under go1.25.13.

### Fixed
- `pkg/guardrail`: simplified the judge reply tokenizer's rune predicate
  (staticcheck QF1001); no behavior change.

## [1.4.0] - 2026-08-20

### Added
- **`pkg/guardrail`: input/output guardrails.** A config-driven way to vet
  messages around the model call. `InputGuard` / `OutputGuard` are named
  policy checks that veto a message by returning a non-nil error (the run
  fails; `errors.Is(err, guardrail.ErrBlocked)` identifies a block). Two
  flavors share the same interfaces:
  - `InputGuardFunc` / `OutputGuardFunc` — deterministic guards (regex,
    denylist, schema checks) as plain functions.
  - `LLMJudge` — an LLM-as-judge guard that makes its own model call to vote
    `ALLOW` / `BLOCK`; implements both interfaces, and self-describes as
    `KindLLM` via the optional `Kinded` interface (`KindOf` defaults
    everything else to `KindDeterministic`). The judge sees the message's
    content parts verbatim plus a rendering of its tool calls (so content
    in tool arguments is vetted too), skips the model call when there is
    nothing to judge, parses replies negation-aware ("Not allowed" never
    reads as an allow), and fails closed on anything ambiguous
    (`ErrJudgeBlocked`).
  `BlockError` carries the guard name, `Kind` and the guard's own error for
  observability. A guard that cannot evaluate a message (e.g. the judge's
  provider errored) still fails the run, but with `ErrEvalFailed` instead
  of `ErrBlocked`, so metrics don't count outages as policy blocks.
- **`pkg/agent` consumes guards via config.** `Config` and
  `PlanExecuteConfig` gain `InputGuards` / `OutputGuards` slices — pass the
  guards you want and the agent runs them with no further wiring. ReAct
  runs input guards on each user message before it first reaches the model
  (including messages appended between invocations of a carried-over
  `State`, tracked by the `State.InputGuarded` watermark) and output guards
  on every assistant message; Plan-and-Execute runs input guards on the
  request before the planner and output guards on every executor assistant
  turn and on the final answer.

### Changed
- **`pkg/eval`: `LLMJudge` shares its judge plumbing with `pkg/guardrail`**
  (internal `judgecall` helper: provider/model validation + the one-shot
  system+user call). API and scoring behavior are unchanged; only the
  misconfiguration error strings differ slightly.

### Docs
- New `docs/concepts/guardrail.md` concept page (linked from the docs index
  and the agent page), `examples/guardrails` demonstrating deterministic and
  LLM-as-judge guards offline (registered in the root README examples
  table), and ADR-018 recording the design.

## [1.3.0] - 2026-07-21

### Added
- **`memory/okf`: complete OKF v0.1 implementation.** The backend now covers
  the whole spec (audited section by section against the official `SPEC.md`),
  not just ingest + search:
  - `LoadBundle`/`LoadBundleFS` return a `*Bundle` carrying everything beyond
    the concepts: per-directory `index.md` progressive disclosure (with
    `IndexFor`/`SynthesizeIndex`), `log.md` change history parsed into
    date-grouped entries with their conventional kind markers, numbered
    citations (`Citations`/`ParseCitations`) and the declared `okf_version`.
  - The link graph: `Outlinks`/`Inlinks`/`Neighborhood`, plus `GraphExpander` —
    a `memory.Store` decorator that appends a hit's graph neighbors to
    retrieval results with decayed scores.
  - Hierarchy navigation: `Children`/`Dirs`/`Parent`/`Concept`, and a second
    ReAct tool, `okf_browse` (`NewBrowseTool`), so an agent can explore a
    bundle before searching it.
  - Producer side: `Marshal` and `WriteBundle` render concepts and whole
    bundles back to disk. Producer-defined frontmatter keys are preserved
    under the `fm.` metadata prefix and written back, so round-tripping keeps
    unknown fields.
  - `Validate`/`HasErrors`: the strict conformance counterpart to the
    permissive loader — frontmatter presence, required `type`, reserved-file
    structure, timestamps, broken links and spec-version checks, each reported
    as an error or warning.
  - New retrieval filters: `FilterSince`/`FilterUntil` (ISO-8601 timestamp
    post-filters), `MetaSection` (restrict to `# Schema`/`# Examples`/
    `# Citations` chunks), and the `resource` URI folded into the indexed text.
- **`pkg/memory/bm25`: native BM25 lexical store.** An in-memory inverted
  index (Okapi BM25, Lucene-style IDF) behind a code-aware `Tokenizer` that
  indexes a compound identifier whole AND by its parts — `customer_id` matches
  queries for `customer_id`, `customer` or `id`, and the concept carrying the
  literal identifier outranks one that merely mentions the parts.
  Goroutine-safe, exact metadata filters, `Delete`, idempotent re-ingestion by
  stable chunk ID.

### Changed
- `memory/okf`'s store now wraps `pkg/memory/bm25` instead of the SQLite/FTS5
  store: the lexical path is dependency-lighter, scores are standard BM25
  values, and compound identifiers rank exactly. The SQLite store is unchanged
  and remains the vector/hybrid backend (`examples/okf-rag` still composes
  both under `memory.HybridRetriever`).

### Security
- `memory/pgvector`: bump `golang.org/x/text` v0.29.0 → v0.39.0 to fix
  **GO-2026-5970** (infinite loop on invalid input), reachable via
  `pgxpool.New`.

### Docs
- New `docs/concepts/okf.md` concept page for the OKF backend, linked from the
  docs index, the memory concept page and the RAG pattern.

## [1.2.2] - 2026-07-20

Documentation-only release. No source, API or dependency changes — the module
pins move to v1.2.2 so the published tags stay internally consistent.

### Docs
- Dropped ADR references from the user-facing pages under `docs/`. Those pages
  are for people implementing against galdor; the record of why a decision was
  made belongs to `docs/adr/`, which is unchanged and still linked from
  `docs/README.md`. Touches `quickstart.md`, `ops.md`, `security.md`,
  `concepts/memory.md`, `concepts/replay.md` and `patterns/rag.md`.
- `docs/security.md`: the LLM06 operator note told readers to "pair with a
  future ADR-008 (tool sandboxing)" — but ADR-008 is observability
  instrumentation and no sandboxing ADR exists, so the pointer was dead and
  implied a mitigation galdor does not ship. It now states the real boundary:
  galdor validates tool inputs but does not isolate tool bodies, so sandboxing
  untrusted tool execution is the operator's job.
- `docs/concepts/replay.md`: the fixture-invalidation gotcha now says what to do
  when `pkg/schema` fields change (re-record) rather than noting that such
  changes are ADR-gated.

## [1.2.1] - 2026-07-10

### Security
- **Bump the minimum Go to 1.25.12** across every module to pick up the
  standard-library fix for **GO-2026-5856** (Encrypted Client Hello privacy leak
  in `crypto/tls`), which govulncheck found reachable via the web UI
  (`internal/ui`), the MCP HTTP client (`pkg/mcp`) and graph SVG rendering
  (`pkg/graph`). `GOTOOLCHAIN=auto` pulls the patched toolchain; no source
  changes. `govulncheck` is clean under go1.25.12.

## [1.2.0] - 2026-07-10

### Added
- **Hybrid retrieval via Reciprocal Rank Fusion** (`memory.HybridRetriever`):
  fuses any number of retrieval sources (e.g. a lexical BM25 store and a dense
  vector retriever) with RRF (k=60), reusing the existing `Store`, `Retriever`
  and `Embedder` unchanged. A new `memory.Searcher` interface (the read half of
  `Store`) is what sources satisfy. Additive, pure-Go, no new dependencies.
  See ADR-017.
- **OKF knowledge backend** (`memory/okf`): a `memory.Store` over Open Knowledge
  Format bundles (markdown + YAML frontmatter in a git tree). Loads a bundle,
  chunks concept-first (folding title/description/tags into the indexed text),
  and retrieves via BM25 by wrapping the SQLite/FTS5 store. Ships
  `okf.NewSearchTool` for ReAct agents. Tag-membership filtering and link-graph
  outlinks are handled inside the module (via a reserved `FilterTag` key and
  metadata) without changing the core `memory.Query` contract. The frontmatter
  parser is dependency-free. See ADR-016.
- **`examples/okf-rag`**: end-to-end RAG over an embedded OKF bundle with
  `--mode bm25` and `--mode hybrid`, composing the OKF store's BM25 with a dense
  retriever under `HybridRetriever`.

### Docs
- ADR-016 (OKF backend) and ADR-017 (hybrid RRF); `docs/concepts/memory.md` and
  `docs/patterns/rag.md` document the new retriever and backend.

## [1.1.0] - 2026-06-26

### Added
- **Amazon S3 Vectors memory backend** (`memory/s3vectors`): a serverless,
  AWS-native `memory.Store` — a drop-in alternative to `memory/pgvector` and
  `memory/qdrant` for deployments that want durable vector storage without
  operating a database. Credentials resolve via the default AWS credential
  chain; the vector index is auto-created on `Open` (the vector bucket must
  pre-exist); the chunk body is stored as non-filterable metadata so it
  round-trips with query results. Verified end-to-end against a live S3 Vectors
  bucket, including `PutVectors` batching, query pagination, multi-page delete,
  and multi-key `$and` metadata filters.

### Changed
- Bumped `aws-sdk-go-v2` to v1.42.0 and `smithy-go` to v1.27.1 across the
  AWS-touching modules (required by the S3 Vectors SDK; backward-compatible —
  the only core change is a retry preview gated behind an opt-in env flag).

## [1.0.0] - 2026-06-12

galdor 1.0. The public API under `pkg/` is now **stable under SemVer**:
breaking changes only land in a future major version. `internal/` remains
implementation detail, and the CLI's YAML config format is versioned
independently (`version: 1`).

What 1.0 means here, concretely: four provider adapters (Anthropic, OpenAI
+ compatible hosts, Google, Bedrock) behind one capability-gated interface;
type-safe tools with reflection-derived schemas; a generic graph runtime
with checkpoints, interrupts and streaming; ReAct and Plan-and-Execute
helpers; Supervisor/Swarm multi-agent; MCP client + server (stdio, SSE,
Streamable HTTP) and A2A; memory backends (in-mem, SQLite/BM25, pgvector,
qdrant) with provider-backed embedders; schema-bound structured output; an
eval framework with CI gates; deterministic replay; OTel-native
observability with an embedded SQLite store and dashboard; and a
nine-verb CLI (`scry`, `ui`, `mcp`, `weave`, `trial`, `cast`, `council`,
`spellbook`, `doctor`) whose config-driven verbs run agents, teams and
eval suites from YAML — no Go required.

### Fixed
- **`--help` exits 0 everywhere.** Every verb and subcommand that parses
  flags treated `-h`/`--help` as a usage error (exit 64); asking for help
  now prints the usage and exits 0, uniformly across all 9 verbs and their
  subcommands.

### Docs
- README install snippet notes the `$GOBIN`-on-PATH gotcha (with a pointer
  to `galdor doctor`); observability.md documents that galdor spans nest
  under any caller-provided parent span via standard context propagation.
- `SECURITY.md` added (private reporting via GitHub Security Advisories);
  README/ARCHITECTURE state the SemVer commitment; ROADMAP labels remaining
  items as post-v1.0.

### Build
- Submodule `require` pins bumped v0.15.1 → v1.0.0; `cmd/galdor` tagged
  last. No new dependencies.

## [0.15.1] - 2026-06-12

Post-audit hardening: a second full audit pass over everything the
v0.9.1–v0.15.0 series shipped. The code findings were small; each fix has a
regression test. Green under `go test -race`, `go vet`, golangci-lint
v2.12.2 and gosec across the affected modules.

### Fixed
- **A2A task snapshots no longer alias the live Metadata map.** A
  `tasks/get` snapshot shared the map with the stored task, so the
  Metadata merge a concurrent `tasks/send` performs could race with (or
  bleed into) the snapshot's reader. Snapshots now deep-copy Metadata.
- **`spellbook` rejects NUL bytes in spell names/versions**, alongside the
  existing path-separator and `..` checks.
- **`cast`/`council` stdin handling is explicit.** A stdin read error or a
  piped input at/over the 1 MiB cap is now an error, never a silent empty
  or truncated input. `trial` rejects a non-positive `timeout_per_case`.
- **JSON-encode failures name the right verb** (`mcp ls --json` no longer
  reports its error as `scry:`).

### Changed
- The MCP Streamable HTTP **client** transport buffers up to 64 in-flight
  replies (was 8) and documents the backpressure behavior.
- `provider.ResponseFormat` documents the per-provider behavior: on
  Anthropic a JSONSchema request replaces Tools/ToolChoice and is
  Generate-oriented (Stream surfaces raw tool deltas); OpenAI/Google
  support it natively in both paths. `memory.Chunk.Embedding` documents
  that retrieved slices must not be mutated.

### Docs
- README: the CLI section now lists every verb (mcp, weave, trial, cast,
  council, spellbook, doctor were missing), the examples tables include the
  six new examples, and the comparison table reflects the client-side
  Streamable HTTP transport. ARCHITECTURE.md reconciled (15 ADRs, layered
  view, full verb list). `.gitignore` covers example-directory binaries.

### Tests
- New regressions: A2A snapshot Metadata copy, spellbook NUL-byte
  rejection, and a two-worker supervisor test pinning per-worker closure
  capture (verifying a reported audit finding was a false positive).

## [0.15.0] - 2026-06-12

Ecosystem & adoption: lower the friction of the first integration. Green
under `go test -race`, `go vet`, golangci-lint v2.12.2 and gosec across the
root and the CLI module.

### Added
- **`galdor doctor`** — an environment check that prints a checklist: the
  Go toolchain (and whether `go` is on PATH for building from source),
  whether the `go install` bin directory is on PATH, which provider
  credential env vars are set (values never printed), and whether the trace
  store is reachable/writable. Exits 1 on a hard failure, 0 otherwise.
- **`examples/integration-http-interpret`** — a complete copy-paste HTTP
  service wrapping an agent: structured output as the API contract, OTel
  tracing into the SQLite store, a health endpoint, and graceful shutdown.
  The "ship the example, not the abstraction" answer to "how do I serve an
  agent" — galdor has no `pkg/serve` on purpose.
- **Feedback intake** — `docs/feedback/` and GitHub issue templates (bug
  report, feature request, integration feedback).

### Build
- Submodule `require` pins bumped v0.14.0 → v0.15.0; `cmd/galdor` tagged
  last. No new dependencies.

## [0.14.0] - 2026-06-12

Schema-bound structured output: a Go type in, a decoded Go value out.
Green under `go test -race`, `go vet`, golangci-lint v2.12.2 and gosec
across the root and the affected provider modules.

### Added
- **`provider.GenerateStructured[T]`** — constrain a model's reply to the
  shape of a Go struct and get it back decoded in one call. It derives a
  JSON Schema from `T` (the same `json` / `jsonschema` tags tools use),
  sets `Request.ResponseFormat`, calls `Generate`, and decodes the reply
  via `schema.ParseJSON` (tolerating code fences / surrounding prose).
- **`provider.JSONSchemaFor[T]`** — the derived schema bytes on their own,
  for setting `ResponseFormat.Schema` by hand or reusing across calls.
- **Anthropic structured output.** Anthropic now reports
  `StructuredOutput: true`: a `json_schema` request is expressed as a
  single forced tool whose `input_schema` is the schema, and the tool reply
  is unwrapped back into the message text. Structured output now works with
  OpenAI, Google, and Anthropic. Bedrock stays unsupported (it fronts
  several model families).
- `examples/structured-output`.

### Docs
- Removed ADR references and design-rationale notes from the user-facing
  concept docs and example READMEs — they now read as implementer
  documentation, not maintainer notes. (ADRs stay under `docs/adr/`.)

### Build
- Submodule `require` pins bumped v0.13.0 → v0.14.0; `cmd/galdor` tagged
  last. No new dependencies.

## [0.13.0] - 2026-06-12

The prompt registry ships, completing the CLI surface — every advertised
verb is now implemented. Green under `go test -race`, `go vet`,
golangci-lint v2.12.2 and gosec across the root and the CLI module.

### Added
- **`pkg/spellbook`** — a versioned prompt registry. `Spell` (name +
  version + template + metadata), `Book` (`Get` / `Latest` / `List`), an
  in-memory `New` and a file-backed `Open` (one raw `.md` per version, so
  prompts diff and review like code), and `Spell.Render` over Go
  `text/template` (a missing key errors rather than emitting `<no value>`).
  Stdlib-only — the core module stays dependency-light.
- **`galdor spellbook list | show | diff | render`** — manage a spell
  directory from the CLI (`diff` is a unified +/- line diff). `--dir`
  defaults to `$GALDOR_SPELLBOOK`, then `./spells`. `examples/spellbook`.
- **`system_spell` in the agent block** — `cast` / `council` / `trial`
  agents can pull their system prompt from a versioned spell
  (`system_spell: {name, version}`) instead of inlining it, so a fleet
  shares one reviewed prompt. Mutually exclusive with inline `system:`.

### Changed
- The CLI usage no longer has a "planned" section — `spellbook` was the
  last unimplemented verb.

### Build
- Submodule `require` pins bumped v0.12.0 → v0.13.0; `cmd/galdor` tagged
  last (ADR-014 D3). No new dependencies.

## [0.12.0] - 2026-06-12

The config-driven verbs are complete: an agent and a multi-agent team now
run from a YAML file, on the same agent block `trial` already used. Green
under `go test -race`, `go vet`, golangci-lint v2.12.2 and gosec across the
root and the CLI module.

### Added
- **`galdor cast <agent.yaml> "<input>"`** — run a ReAct agent from a YAML
  agent block (provider + model + optional system/tools), no Go required.
  Input is a positional argument or piped on stdin. `--trace [--db PATH]
  [--run-id ID]` records the run — provider, tool and node spans — to the
  span store, so it shows up in `galdor scry` / `ui` / `weave`. Flags are
  honored wherever they appear (a "--" terminator protects literal-dash
  input). `examples/cast-agent`.
- **`galdor council <topology.yaml> "<input>"`** — run a multi-agent
  orchestration from YAML. `mode: supervisor` (default) wires a routing LLM
  that delegates to named worker agents; `mode: swarm` wires peers that hand
  off to each other. Each worker is an agent block. `examples/council-team`.

### Fixed
- **`galdor version` reports the real version when installed via `go install`.**
  It previously always printed `0.0.0-dev`: the version was only ever set by
  an `-ldflags` injection that no build actually performed, and
  `go install …/cmd/galdor@vX` passes no ldflags. It now falls back to the
  module version Go embeds in the binary (`runtime/debug.ReadBuildInfo`), so
  a go-installed binary reports its tag, a local build reports the VCS
  revision, and an explicit ldflags injection still wins. The MCP
  server/client info reports the same resolved version.

### Build
- Submodule `require` pins bumped v0.11.0 → v0.12.0; the `cmd/galdor` module
  is tagged last (its `go.sum` seals against the published siblings, per
  ADR-014 D3). New dependency `go.opentelemetry.io/otel/sdk` in the CLI
  module (for `cast --trace`).

## [0.11.0] - 2026-06-11

Config-driven evaluation from the CLI, and the module-structure change that
makes config-driven verbs possible without bloating the core. Green under
`go test -race`, `go vet`, golangci-lint v2.12.2 and gosec across the root
and the new CLI module.

### Added
- **`galdor trial <suite.yaml>`** — run a declarative evaluation suite, no
  Go required. The YAML maps to `pkg/eval`: a dataset of cases, a subject
  (an *agent block* — provider + model + optional tools/system), and
  scorers (`contains`, `exact`, `regex`, `llm_judge`). Exit code is a CI
  gate (0 pass / 1 below `min_pass` / 2 setup error); `--json` for
  machine-readable output. `examples/trial-suite` ships a complete suite.
- **Declarative config format (ADR-014).** YAML parsed with
  `goccy/go-yaml` into typed structs under strict mode: an unknown key
  fails with its `[line:col]` position, and `version: 1` is required.
  Providers resolve via `providerset` with the API key read from the
  environment (never the file); tools resolve from builtins + MCP servers.
  Custom Go tools/scorers stay library-only.

### Changed
- **`cmd/galdor` is now its own Go module (ADR-014 D3).** A config-driven
  verb must construct providers via `providerset`, which pulls the adapter
  stack and the AWS SDK. Splitting the binary into its own module keeps the
  **core module (`pkg/`, `internal/`) provider-free and dependency-light —
  unchanged at 6 direct**; library consumers of `pkg/...` never pull
  `providerset`, the adapters, or the AWS SDK. Still one binary;
  `go install github.com/YasserCR/galdor/cmd/galdor@v0.11.0` is unchanged.

### Build
- New module `github.com/YasserCR/galdor/cmd/galdor` (11 modules total),
  tagged last in the release so its `go.sum` seals against the published
  siblings. New dependency `github.com/goccy/go-yaml` (MIT, pure-Go) lives
  in the CLI module only. Submodule `require` pins bumped v0.10.0 →
  v0.11.0.

## [0.10.0] - 2026-06-11

CLI surface: two verbs whose engines already shipped now have a command, and
the binary stops advertising verbs it never intends to build. No library
behavior changes for existing code; the one new library symbol is a client
transport. Green under `go test -race`, `go vet`, golangci-lint v2.12.2 and
gosec across the root module.

### Added
- **`galdor mcp`** — serve galdor's builtin tools over MCP, or inspect any
  MCP server. `galdor mcp serve` exposes `time`/`math` (and, guard-gated,
  `file_read` via `--base-dir` and `http_get` via `--allow-host`/
  `--allow-any-host`) over stdio (default) or Streamable HTTP (`--http`).
  `galdor mcp ls` / `galdor mcp call` are a debugging client against either
  an `http(s)://` URL or a subprocess after `--`.
- **`galdor weave <run-id>`** — render a recorded run's graph topology to
  SVG (`-o`), dump it as JSON (`--format json`), or validate it
  (`--check`: dangling edges, unknown entry, unreachable nodes). Reads the
  same `graph.Spec` the dashboard renders, captured per run in the trace
  store.
- **`mcp.NewStreamableHTTPClientTransport(url)`** — a client-side
  Streamable HTTP transport, the dialer counterpart of
  `NewStreamableHTTPTransport`. Request/response only (initialize / list /
  call); echoes the server-minted `Mcp-Session-Id`. This is what lets the
  CLI client (and any caller) reach a Streamable HTTP server.

### Changed
- **CLI surface pruned (ADR-013).** `serve`, `recast` and `forge` were
  removed from the binary — `serve`/`forge` contradict explicit non-goals
  (no `pkg/serve`; no scaffolding — templates rot against a moving pre-v1.0
  API, the pattern create-react-app/Buffalo/LangChain retired), and
  `recast` is subsumed by `scry replay`. The supported scaffolding path is
  Go's own `gonew` over the compiler-verified `examples/`. The usage text
  now separates implemented Commands from Planned verbs, so the binary
  never advertises capability it lacks.

### Build
- Submodule `require` pins bumped from v0.9.1 to v0.10.0 across providers/*,
  memory/*, providerset and examples.

## [0.9.1] - 2026-06-11

Post-audit follow-up: three provider fixes whose earlier cleanup only landed
in one of several places, plus the regression tests and documentation the
audit verification flagged as missing. Each code fix has a permanent
regression test (red→green where the bug was reproducible). Green under
`go test -race`, `go vet` and the build across the root module and the nine
submodules.

### Fixed
- **Google streaming surfaces in-stream errors.** A `{"error":{...}}` frame
  delivered mid-stream by Gemini is now returned as a classified
  `*provider.APIError` instead of being swallowed and ending the stream with
  a synthesized, apparently-successful `MessageStop` (the same fix OpenAI
  already had). A prompt blocked by the safety filter mid-stream now errors
  too, matching the non-streaming `Generate` path.
- **Bedrock echoes signed reasoning blocks.** A signed extended-thinking
  block is now re-emitted on the assistant turn that carries `tool_use`, as
  the Converse API requires ("include the text and its signature
  unmodified") — so a `Reasoning.Enabled` + tools loop can complete a
  round-trip on Claude-on-Bedrock. Unsigned reasoning is still skipped.
- **Embedder dimension auto-detect is race-free.** The OpenAI and Google
  `Embedder.dim` cache now uses an atomic, matching the HTTP embedder; the
  types are documented "safe for concurrent use" and a concurrent
  `Embed`/`Dimensions` no longer races (confirmed under `-race`).

### Changed
- Behavior change implied by the two streaming/Bedrock fixes above: Google
  `Stream` now returns an error (rather than a truncated success) on an
  in-stream error frame or safety block, and Bedrock requests now include the
  signed reasoning block on assistant turns carrying `tool_use`. Both are
  bug fixes; call them out if you depended on the prior (silent) behavior.

### Tests
- Added the regression tests the audit verification found missing: duplicate
  in-flight JSON-RPC id rejection over Streamable HTTP MCP (returns 409),
  qdrant rejecting reserved `__`-prefixed metadata keys, and the SQLite
  vector-store dimension-mismatch error (the in-memory store already had its
  own).

### Docs
- Example READMEs added for `examples/eval-suite` and `examples/memory-rag`
  (closing the "each example has its own README" claim). Corrected stale API
  references (`providerset.md`, `from-eino.md`, `graph-interrupt`), a dead
  link in `queue-worker.md`, the `ARCHITECTURE.md` adapter/store/e2e entries,
  delivered-but-unchecked `ROADMAP.md` items, the dependency count in
  `README.md`, and the CLI usage footer.

### Build
- Submodule `require` pins bumped from v0.9.0 to v0.9.1 across providers/*,
  memory/*, providerset and examples.

## [0.9.0] - 2026-06-10

Pre-alpha audit cleanup: the ~45 low-severity findings from the audit's §4,
swept across every subsystem. Each fix landed with a regression test
(reproduced failing first where a failure was reproducible; the rest are
documented as defensive hardening). A handful change observable behavior —
they're called out below. Green under `go test -race`, golangci-lint v2.12.2,
gosec and govulncheck across all nine modules (go1.25.11).

### Changed
- **Retry hardening.** A negative/zero `Multiplier` is clamped to the
  fixed-interval floor (1.0) and the exponential schedule saturates at
  `MaxDelay`, so a hostile config can no longer produce a negative delay that
  spins in a hot retry loop. Provider adapters now also parse an HTTP-date
  `Retry-After` (not just a seconds count).
- **Anthropic `max_tokens` default raised** from 1024 to
  `anthropic.DefaultMaxTokens` (4096) — the old default truncated long
  answers. `provider.Request.MaxTokens` documents the cross-provider
  asymmetry. Google's embedder now sends the API key in a header (not the
  `?key=` query string, which leaks into proxy logs), and model ids are
  path-escaped.
- **Latency percentiles use true nearest-rank.** `scry stats` P95/P99 of a
  small sample returned the *minimum* before; they now report the correct
  high-percentile value.
- **`eval.Config.MinPass` is now `*float64`.** nil means the 1.0 default;
  `eval.Threshold(0)` expresses report-only (accept any pass rate), which a
  bare `0` could not. `RunAndExit` rejects out-of-range thresholds.
- **MCP version negotiation.** The server echoes a client's requested
  protocol version only when it supports it (otherwise it answers with its
  own), and rejects requests whose `jsonrpc` field isn't `"2.0"`. MCP client
  calls get a default 30s timeout (`WithCallTimeout`) when the caller's
  context has no deadline.
- **`galdor scry tail` honors Ctrl-C** (SIGINT is now wired into the command
  context) and reports the final post-redirect URL from `http_get`.

### Fixed
- **Data races**: the MCP client's server-info fields, and the
  instrumented-stream span teardown (which also no longer leaks an open span
  when a stream is abandoned — the span ends on context cancellation).
- **Providers**: redacted-thinking blocks round-trip (Anthropic), a tool_use
  with empty args emits `input: {}`, `cache_control` lands on the last block
  (including tool calls), Bedrock stream events carry the model, swallowed
  decode errors in the OpenAI/Bedrock response paths now surface, the
  Bedrock embedder omits the v2-only fields for Titan v1 and splits Cohere
  batches at 96, and the SSE readers honor a per-call context mid-read.
- **Streaming strip**: a `<think>` tag with attributes split across deltas is
  no longer leaked, and the terminal `MessageStop.Message` is stripped too.
- **Memory**: `memory/sqlite` pins its `:memory:` connection (data no longer
  vanishes if the pool drops it) and aliases the FTS rowid to a stable
  `INTEGER PRIMARY KEY`; `InMemoryStore` deep-copies chunks so it can't alias
  caller slices/maps; pgvector's `parseVector` errors on malformed input
  instead of silently returning nil; the `Retriever` errors when the embedder
  returns ≠1 vectors; the `Window` re-enforces its token cap after
  summarization.
- **Graph**: a run-level timeout error is wrapped with the elapsed time per
  its doc; `MemoryCheckpointer` can cap retained history
  (`NewMemoryCheckpointerWithLimit`).
- **eval**: the LLM-judge fallback no longer reads digits embedded in words
  (a model name like `gpt4`), duplicate scorers can be disambiguated with
  `eval.Named`, and `testprovider` deep-copies scripted responses.
- **A2A**: an updated `SessionID` / `Metadata` sent with a continuing message
  is applied (merged) instead of dropped; the package doc example compiles.
- **Observability**: `TraceHooks` context keys are distinct types (two
  pointers to a zero-size struct could share an address); `scry stats`
  decodes `\uXXXX` escapes when grouping; the dashboard renders templates to
  a buffer so a mid-render error is a clean 500, not a truncated 200.

## [0.8.0] - 2026-06-10

`memory.Store` contract consistency and correctness fixes from the pre-alpha
audit: the three vector backends (sqlite, pgvector, qdrant) and the in-memory
store now agree on IDs, required embeddings, score scales and metadata
round-tripping, and the observability/replay path no longer drops or
mis-attributes spans. Each fix landed with a regression test (reproduced
failing first, then green). Some previously-silent failures are now loud, so a
few inputs that used to be accepted-but-wrong now error. Green under `go test
-race`, golangci-lint v2.12.2, govulncheck and gosec across all nine modules.

### Changed
- **Retry gives up instead of retrying early.** When a server's `Retry-After`
  exceeds the configured `MaxDelay`, the retry wrapper now stops (returns the
  exhausted error) rather than truncating the wait to `MaxDelay` — truncating
  would retry inside the server's window and earn another 429. A `Retry-After`
  within `MaxDelay` is still honored as a floor (jittered upward only, never
  below the server value).
- **Cross-backend memory semantics are unified and documented.** The README now
  carries a semantics matrix (ID handling, required embeddings, lexical-query
  support, score scale) and the "swap backends by changing one constructor"
  claim is scoped to what actually holds. Vector backends consistently require
  a query embedding and drop anti-correlated (negative-cosine) results.
- **Agents surface the iteration cap.** Hitting the max-iteration limit
  mid-cycle now sets `State.StoppedAtIterationCap` and returns the
  `ErrMaxIterations` sentinel instead of silently returning a partial run.

### Fixed
- **qdrant**: the user's free-form `Chunk.ID` is round-tripped via a reserved
  `__chunk_id` payload key (previously lost on retrieval); caller metadata using
  the reserved `__` prefix is now rejected instead of silently colliding with
  system keys; searches request `with_vector` so retrieved chunks carry their
  embedding.
- **sqlite memory**: lexical (BM25) metadata filtering is pushed into SQL
  instead of being applied after the fact, and JSON metadata paths are quoted
  so keys with special characters no longer break the query; cosine on a
  dimension mismatch returns an error rather than a meaningless score.
- **pgvector**: an HNSW cosine index is created on the embedding column, so
  nearest-neighbor search is no longer a sequential scan over the table.
- **embedders**: the cached embedding dimension is read/written atomically
  (data race under concurrent first calls), and a nil/empty vector in a
  provider response is rejected rather than cached as a zero-dim embedding.
- **observability / replay**: the span tail cursor advances on rowid, so a
  late-ingested span with a low start time is no longer skipped; span ingest
  is idempotent (`INSERT OR IGNORE`); `Shutdown` waits for in-flight async
  exports (`WaitGroup`); per-run span lookup picks the latest trace; fully
  streaming runs are now replayable (`LoadFromStore` includes provider-stream
  spans and skips errored calls); the in-memory trace store caps the pool to a
  single connection so `:memory:` rows stay visible across queries.
- **providers**: Google reports a safety-block as an error instead of an empty
  response and appends (rather than overwrites) multiple system messages;
  Bedrock honors `ToolChoice: none` by stripping tool calls from the response.
- **thinking strip**: trailing whitespace after a stripped `<thinking>` block is
  preserved rather than eaten, so adjacent text isn't joined.

## [0.7.0] - 2026-06-10

Network-surface hardening and cross-provider contract fixes from the
pre-alpha audit: 23 findings across the A2A and MCP servers, the dashboard,
checkpoints, the builtin tools, and the provider adapters. Each fix landed
with a regression test (reproduced failing first, then green). The changes
tighten input handling on the unauthenticated network surfaces and make
several silent failures loud, so some previously-accepted-but-wrong inputs
now error. Green under `go test -race`, golangci-lint v2.12.2, govulncheck
and gosec across all nine modules.

### Security
- **A2A server resource bounds.** The JSON-RPC body is capped (4 MiB), the
  in-memory task store is bounded (cap + oldest-terminal eviction) and
  client task IDs are length-limited, so an unauthenticated peer can no
  longer drive unbounded memory growth.
- **MCP HTTP transports validate Origin** (DNS-rebinding protection per the
  spec) and **require the assigned session id** on the Streamable HTTP and
  SSE transports — an omitted/foreign id no longer bypasses the session.
- **Dashboard rejects DNS-rebinding.** `galdor ui` now refuses requests
  whose `Host` is a domain name (only localhost / IP literals / an opt-in
  `AllowedHosts` are served), closing the rebinding path to captured
  prompts. The stdio MCP transport no longer recurses (and overflows the
  stack) on a stream of blank lines.
- **Builtin tool sandboxes.** `file_read` now resolves symlinks and
  re-checks containment, so an intermediate symlink inside `BaseDir` can't
  escape it; `http_get` re-validates scheme + host on every redirect hop
  (SSRF) and normalizes allowlist entries that carry a port.

### Fixed
- **MCP client reply correlation (H15).** A server-initiated request
  (ping / sampling / roots) sharing an id with an in-flight client call was
  delivered as that call's reply, yielding a silent zero-value result.
  Frames carrying a method are no longer routed to pending callers.
- **A2A polling and lifecycle.** `tasks/get` no longer blocks for the whole
  duration of a running handler (it returns the live "working" snapshot),
  and `tasks/send` against a task in a terminal state is rejected
  (`-32002`) instead of silently re-opening it.
- **MCP server robustness.** A failed listener bind is now surfaced by
  `Serve` (was a silent nil), in-flight dispatches are bounded by a
  semaphore, and the Streamable HTTP transport rejects duplicate in-flight
  request ids instead of clobbering the pending slot.
- **Checkpoints fail loudly.** `MemoryCheckpointer.Save` now returns an
  error when the state can't be faithfully deep-copied — a gob round-trip
  silently drops unexported/func/channel fields and aliases
  non-serializable types — instead of corrupting the checkpoint. Implement
  `graph.Cloner` for such states.
- **Capability validation is enforced (M7).** `Capabilities.ValidateRequest`
  is now called by every adapter's `Generate`/`Stream`, so a request asking
  for a feature the provider doesn't support (e.g. structured output on
  Anthropic) returns `ErrUnsupported` instead of being silently ignored.
- **Cross-provider consistency.** Google now sends *all* system messages
  (not just the last); OpenAI maps reasoning requests to
  `max_completion_tokens` and drops `temperature`/`top_p` for o-series
  models; OpenAI synthesizes a stable tool-call id when the backend omits
  one (so the call isn't dropped); and OpenAI surfaces an in-stream
  `error` frame instead of ending the stream as if it succeeded.

### Build
- Submodule `require` pins bumped from v0.6.2 to v0.7.0 across providers/*,
  memory/*, providerset and examples. No go.sum churn.

## [0.6.2] - 2026-06-10

A follow-up to v0.6.1 that softens the read-side database handling for the
live-watch commands. No API changes.

### Changed
- **`galdor ui` and `scry tail` no longer error on a missing database.**
  v0.6.1 made every read command fail when `--db` didn't exist (to catch a
  mistyped path), but the live-watch commands may legitimately start before
  the writing process has created the store. They now create a missing
  database (and its parent directory) and watch it fill up, printing a
  one-line notice so a typo is still visible. The one-shot inspect commands
  (`scry list` / `show` / `stats` / `replay`) keep the strict
  "database does not exist" error from v0.6.1.

### Build
- Submodule `require` pins bumped from v0.6.1 to v0.6.2 across providers/*,
  memory/*, providerset and examples. No go.sum churn.

## [0.6.1] - 2026-06-10

Audit-driven correctness, reliability and security fixes. All changes are
backward-compatible — no API removals, no behavior changes for code that
wasn't hitting the bugs. Green under `go test -race`, golangci-lint v2.12.2,
govulncheck and gosec across all nine modules.

### Fixed
- **The default HTTP client no longer kills long streams.** It set a 60s
  `http.Client.Timeout`, which bounds the entire exchange *including the
  response-body read*, so any SSE stream — or an extended-thinking
  generation — past 60s was aborted mid-flight. Anthropic, OpenAI, Google
  and `providerset` now bound only the connection and time-to-first-byte
  (`Transport.ResponseHeaderTimeout`), leaving the body's lifetime to the
  request context.
- **Bedrock streaming reasoning.** `Stream` built its `ConverseStreamInput`
  from a five-field subset that dropped `AdditionalModelRequestFields`, so a
  streamed request with `Reasoning.Enabled` silently ran with no thinking
  (while still nulling temperature/top_p and inflating max_tokens). The
  streaming path now carries the full request; confirmed end-to-end against
  Bedrock.
- **`provider.CollectStream` preserves reasoning.** The canonical
  stream→response bridge read only stop-reason/usage/model from the terminal
  event and dropped the thinking part; it now keeps it (with signature).
- **Anthropic thinking round-trip.** A signed thinking block is now echoed
  back on the assistant turn that carries `tool_use`, so a Reasoning+tools
  loop can complete (the API rejects the follow-up otherwise). Unsigned
  reasoning is still skipped.
- **Replay works for tool-using agents.** Tool definitions and tool_choice —
  folded into the v2 replay fingerprint — are now captured on the span
  (`gen_ai.request.tools` / `gen_ai.request.tool_choice`), so a recorded
  fixture for a ReAct agent matches on replay instead of failing with
  `ErrPromptMismatch`.
- **`jsonschema` no longer crashes on recursive embedded types.** An
  exported struct that (transitively) embeds itself overflowed the stack
  (an unrecoverable process abort); it now returns the documented
  recursive-type error.
- **Graph SVG rendering no longer hangs on cyclic graphs.** `RenderSVG`/
  `Inspect` looped forever on a static cycle — and ReAct and Plan-Execute
  graphs are cyclic — because the layout BFS relaxed depth without bound;
  it is now bounded by the node count.
- **Conditional-edge router panics are contained.** A panic in a router
  escaped the synchronous `Invoke` path and crashed the process; it is now
  recovered into a `*PanicError`, matching node-body and `Stream` behavior.
- **The CLI honors flags placed after the run-id.** `scry show <run-id>
  --db PATH` and `scry replay <run-id> -o FILE` (the documented shapes)
  silently ignored the trailing flags — reading the wrong database — because
  stdlib `flag` stops at the first positional; they are now re-parsed.
- **Read-side commands don't fabricate empty databases.** A mistyped `--db`
  no longer silently creates an empty store and reports "no runs" — it fails
  with a clear "database does not exist" error (`store.OpenExisting`). The
  SQLite exporter now creates the parent directory of the default
  `~/.galdor/traces.db` on first write instead of failing on a fresh machine.

### Docs
- README install/status updated to the current release.
- `docs/ops.md`: corrected the CGO claim — galdor uses `modernc.org/sqlite`
  (pure Go, ADR-009), so `CGO_ENABLED=0` is the correct, recommended static
  build, not `CGO_ENABLED=1`.
- `docs/patterns/streaming.md`: fixed the graph-streaming snippet to the
  real API (`StreamWith`, `Event.Type`, `EventNodeStart` / `EventRunEnd`).

### Build
- Submodule `require` pins bumped from v0.6.0 to v0.6.1 across providers/*,
  memory/*, providerset and examples. No go.sum churn — the local
  `replace => ../..` directives keep workspace builds resolving from source.

## [0.6.0] - 2026-06-08

Model reasoning capture across every provider, plus a rustic in-SQLite vector
search for test environments. Additive and non-breaking — with no opt-in, every
provider behaves exactly as before. Green under `go test -race`, golangci-lint
v2.12.2, govulncheck and gosec across all nine modules.

### Added
- **Reasoning capture** (opt-in): a new `schema.ContentTypeThinking` content
  part — with a `ThinkingPart` helper and a `Signature` field — carries model
  chain-of-thought as a first-class, non-text part. `Message.Text()` skips it,
  so every downstream consumer that reads the text is unaffected.
  - `provider.ExtractThinkingBlocks` preserves inline `<think>` reasoning as a
    thinking part instead of discarding it like `StripThinkingBlocks` (which is
    unchanged).
  - `provider.Request.Reasoning` (`ReasoningConfig`: `Enabled` / `Budget` /
    `Effort`) turns on a model's native reasoning per call, advertised via
    `Capabilities.Reasoning` and validated by `ValidateRequest`.
  - All four providers surface native reasoning, in both `Generate` and
    streaming: Gemini thought summaries, Anthropic extended thinking (with
    signature), OpenAI / DeepSeek `reasoning_content`, and Bedrock
    `reasoningContent`. The request path now tolerates thinking parts fed back
    on a later turn.
  - `observability.WithCaptureReasoning` records reasoning under a dedicated
    `gen_ai.reasoning` span attribute, independent of `WithCaptureContent`;
    `gen_ai.completion` stays clean. The `scry` dashboard renders reasoning in
    the span detail and steps views.
- **In-SQLite vector search** (`memory/sqlite`): a rustic, brute-force vector
  search intended for test environments — exercise the RAG stack without an
  external vector store.

### Build
- Pin submodule `require` directives to root `v0.6.0` across the workspace
  (`providers/*`, `memory/*`, `providerset`, `examples`).

## [0.5.0] - 2026-06-03

Bedrock embeddings, per-span labels for observability, and a Go toolchain
floor bump for the patched standard library. Green under `go test -race`,
golangci-lint v2.12.2, govulncheck and gosec across all nine modules.

### Added
- **Bedrock embeddings** (`providers/bedrock`): `NewEmbedder` calls Amazon
  Bedrock embedding models — Titan (`amazon.titan-embed-text-v2:0`) and
  Cohere (`cohere.embed-*`) — and satisfies `memory.Embedder`, so the full
  RAG stack (`pkg/memory` + `memory/pgvector`) runs natively on AWS with no
  external embedding server. Ships unit tests plus a build-tagged integration
  test.
- **Per-span labels** (`pkg/observability`): `WithSpanLabel(ctx, "...")`
  stamps a `galdor.span.label` attribute on the instrumented provider and
  tool spans, context-scoped exactly like `WithRunID`. The dashboard timeline
  and `scry show` render it next to the span type (e.g. `provider.generate ·
  review code`), so steps are distinguishable straight from the timeline
  without opening each span.

### Changed
- ⚠️ **Minimum Go bumped to 1.25.11** (from 1.25.10) across every module, to
  build against the patched standard library (GO-2026-5037 `crypto/x509`,
  GO-2026-5039 `net/textproto`). Patch-level and drop-in — no API or behavior
  change.

### Build
- Pin submodule `require` directives to root `v0.5.0` across the workspace
  (`providers/*`, `memory/*`, `providerset`, `examples`).

## [0.4.1] - 2026-05-30

Hygiene-only patch. No code change.

### Build
- Pin submodule `require` directives to root `v0.4.1` across the workspace
  (`providers/*`, `memory/*`, `providerset`, `examples`), bumping them from
  the stale `v0.3.1` floor left after the v0.4.0 release. Pure go.mod edit —
  no go.sum churn (the local `replace => ../..` directives keep workspace
  builds resolving from source) and no code change. Minimal version
  selection already resolves the root to the newest required version for any
  consumer that depends on it directly; this keeps the submodules' own floor
  consistent with the release.

## [0.4.0] - 2026-05-30

Pre-launch hardening + dashboard redesign. An adversarial audit of the
surface not covered by v0.3.0 (MCP, A2A, multi-agent council, eval,
replay, web UI/CLI) plus a full redesign of the embedded dashboard.
Every bug fix ships a regression test; the release is green under
`go test -race`, golangci-lint v2.12.2, govulncheck and gosec across all
nine modules.

### Added
- **Embedded dashboard redesign** (`internal/ui`): a light, professional
  "Studio" theme (neutral slate + a single indigo accent) replacing the
  dark/neon look; an **interactive execution graph** whose nodes link to
  their step and show duration/status on hover (`graph.NodeAnnotation` +
  `Spec.RenderSVGAnnotated`); the `/graph` viewer now auto-loads the
  selected run's recorded topology (run dropdown, `?run=<id>`); and a
  richer timeline with a top time axis, gridlines, per-bar durations and
  depth-indented span names.
- **`graph.NodeAnnotation` + `Spec.RenderSVGAnnotated`** (`pkg/graph`):
  additive; `RenderSVG` is unchanged.
- **`council.ErrMaxHopsExceeded`, `council.ErrUnknownHandoffTarget`**: a
  Supervisor/Swarm run that is capped or misrouted now returns a
  detectable sentinel instead of a silent empty result.
- **`replay.ErrNilResponse`**: replaying a recorded nil response returns
  a descriptive error instead of `(nil, nil)`.

### Changed
- ⚠️ **Replay fixture format bumped to v2** (`replay.CurrentFixtureVersion`):
  the request fingerprint now folds in `Tools` and `ToolChoice` (and the
  model), so changing a run's available tools correctly invalidates a
  recorded answer. v1 fixtures are rejected and must be re-recorded.
- ⚠️ **Swarm handoffs are enforced at runtime**: an agent can only hand
  off to a target it declared in `Handoffs`; an undeclared `handoff_to_*`
  is rejected (returned to the model as an error result) instead of
  silently transferring control.
- ⚠️ **A2A client defaults are stricter**: cross-host redirects are
  rejected on card discovery (SSRF) and response bodies are size-capped
  (OOM); override via `WithHTTPClient` if you need the old behavior.

### Fixed
- **MCP** (`pkg/mcp`): a panicking tool no longer crashes the server
  process (recovered into a JSON-RPC error); the StreamableHTTP transport
  correlates replies by JSON-RPC id (no more dropped/cross-talked replies
  under concurrent same-session requests); the client no longer leaks its
  dispatch goroutine on `Close`; inbound messages are size-capped; the
  initialize handshake echoes the client's protocol version.
- **A2A** (`pkg/a2a`): a client-controlled `*Task` is now guarded by a
  per-task mutex (fixes a remote-triggerable data race / crash).
- **Eval** (`pkg/eval`): the shared `*Regex` scorer is compiled under a
  `sync.Once` (fixes a `-race` failure); the LLM-judge score parser no
  longer mis-reads numbers embedded in prose (no false PASS/FAIL); the
  runner honors context cancellation and recovers panicking
  Subjects/Scorers (one bad case errors instead of aborting the batch);
  `ExactMatch` no longer passes on empty expected-vs-actual; duplicate
  scorer names are rejected at setup.
- **Replay** (`pkg/replay`): lenient mode serves same-prompt calls in
  recorded order instead of collapsing to the last; cloned responses are
  deep-copied (nested image bytes / tool-call arguments no longer alias
  the recording).
- **UI/CLI**: `/api/graph/svg` caps request body and node count; the SSE
  endpoint clamps a minimum poll interval; `galdor ui` warns when binding
  to a non-loopback address (no auth); the `scry replay` CLI no longer
  panics on a short fingerprint. Also fixes the graph SVG node-fill bug
  (`fill="%q"` rendered empty).

## [0.3.1] - 2026-05-30

Hygiene-only patch. No code change.

### Build
- Pin submodule `require` directives to root `v0.3.1` across the
  workspace (`providers/*`, `memory/*`, `providerset`, `examples`),
  bumping them from the stale `v0.1.0` floor. Pure go.mod edit — no
  go.sum churn (the local `replace => ../..` directives keep workspace
  builds resolving from source) and no code change. Minimal version
  selection already resolves the root to the newest required version for
  any consumer that depends on it directly; this keeps the submodules'
  own floor consistent with the release instead of trailing at v0.1.0.

## [0.3.0] - 2026-05-30

Correctness & consistency release. Driven by an adversarial audit of the
provider adapters, graph runtime, and memory backends: it closes a class
of "capability lies" (adapters advertising features they didn't wire),
brings the streaming graph path to parity with the synchronous one, and
makes checkpoints, retries, and memory results behave consistently.

No exported function or type was removed or had its signature changed;
the only new public API is additive. Several bug fixes do change
observable behavior — see **Changed** for the ones integrators should
note.

### Added
- **`Runnable[S].StreamWith(ctx, initial, opts)`** (`pkg/graph`): the
  option-taking streaming variant, at parity with `InvokeWith`. It drives
  `Checkpointer`, `Hooks`, run/node `Timeout`, `MaxSteps`, and
  `InterruptBefore` gating, and recovers node panics into an `EventError`
  carrying a `*PanicError` instead of crashing the process. `Stream` now
  routes through it; interrupts surface as a terminal `EventError`
  wrapping `ErrInterrupted`.
- **`graph.Cloner[S]` interface** (`pkg/graph`): lets a state type provide
  a precise deep copy for checkpointing. `MemoryCheckpointer` uses it when
  the state implements it, falling back to a gob round-trip.
- **Bedrock `user_id` metadata**: the Bedrock adapter now forwards
  `Request.Metadata["user_id"]` via Converse `RequestMetadata`, matching
  the Anthropic and OpenAI adapters.

### Changed
- **Honest capabilities** ⚠️: Bedrock now reports `StructuredOutput: false`
  and `PromptCaching: false`, and Google reports `PromptCaching: false` —
  those adapters do not yet wire `Request.ResponseFormat` /
  `schema.CacheControl`, and reporting the features as available silently
  produced free-form text or uncached prompts. `Capabilities.ValidateRequest`
  now also enforces the `CacheControl` vs `PromptCaching` check its doc
  already promised.
- **Retry caps and determinism** ⚠️ (`pkg/provider`): `MaxDelay` is now a
  hard ceiling applied *after* jitter, and it also bounds a server's
  `Retry-After` (a hostile `Retry-After: 86400` no longer sleeps for a
  day). A *negative* `Jitter` disables jitter for deterministic backoff;
  the zero value still means the 0.25 default, so existing callers are
  unchanged.
- **Bedrock honors `Retry-After`** ⚠️: throttling / quota errors now
  surface the HTTP `Retry-After` header on `APIError.RetryAfter`, so the
  retry wrapper uses the server-suggested backoff (parity with the HTTP
  adapters).
- **Consistent vector results** ⚠️: the pgvector and qdrant backends now
  drop anti-correlated (negative-cosine) chunks, matching the sqlite and
  in-memory backends — `Retrieve` returns the same result *set* across all
  four. Verified against live Postgres + pgvector and Qdrant.
- **Immutable checkpoints** ⚠️ (`pkg/graph`): `MemoryCheckpointer.Save`
  now deep-copies state so a later node mutating shared slices or maps can
  no longer corrupt an already-saved checkpoint. The `Checkpointer`
  interface documents this immutability contract.
- **Anthropic stream truncation** ⚠️: the Anthropic adapter now synthesizes
  a terminal `EventMessageStop` (carrying the accumulated usage and model)
  when the connection drops before `message_stop`, matching the other
  three adapters.

### Fixed
- **`schema.ParseJSON[T]`** now tolerates trailing prose after the JSON
  value (e.g. `{"a":1}\n\nHope that helps!`), not only leading prose, as
  the doc already claimed.
- **FTS5 lexical search** (`memory/sqlite`) no longer raises a syntax
  error on queries containing `AND` / `OR` / `NOT` or operator characters;
  each token is quoted as an FTS5 string literal.
- **JSON Schema generation** (`internal/jsonschema`): embedded
  pointer-to-struct fields are now promoted like `encoding/json` does
  (previously they leaked as a spurious property and, under
  `additionalProperties:false`, made the schema reject the model's correct
  output); `map[string]T` now emits the value schema instead of discarding
  it.
- **InMemoryStore ranking** (`pkg/memory`): a vector query no longer mixes
  cosine and lexical scores in one ranked list — chunks without an
  embedding are skipped rather than scored on an incomparable scale.
- **`graph.MergeHooks`** no longer mutates the caller's backing array when
  spread from a slice; `runLoop`'s per-node timeout no longer accumulates
  timers across a long run.
- **Bedrock `ToolChoiceNone`** keeps the tool *definitions* declared (only
  the choice is omitted) instead of dropping the entire tool config, which
  could invalidate a follow-up turn carrying prior `tool_result` blocks.

## [0.2.0] - 2026-05-23

Phase 11 of the roadmap — direct-caller ergonomics, driven by the first
integrator report (Telegram interpreter migration from LangChain).
The non-agent `Provider.Generate` path is now as ergonomic as the
agent loop: typed errors, tolerant JSON parsing, importable test
provider, surfaced retry policy, and a first-class docs page.

### Added
- **Typed error wrappers** (`pkg/provider`): `*RateLimitError`,
  `*AuthError`, `*InvalidRequestError`, `*TransientError`,
  `*ContextLengthError`, `*UnsupportedError`. All embed `*APIError`
  and support `errors.As` for idiomatic Go classification. Adapters
  emit them via `provider.Classify`. Backward compatible with
  existing `errors.Is(err, ErrRateLimited)` and `errors.As(err,
  &apiErr)` patterns via the unwrap chain. See ADR-012.
- **`schema.ParseJSON[T any]`** (`pkg/schema`): tolerant LLM JSON
  parser. Strips Markdown code fences, extracts JSON from
  surrounding prose, returns `*schema.BadOutputError` with capped
  raw input on failure. Stdlib-only; no LLM-driven repair. See
  ADR-011.
- **`schema.BadOutputError`** (`pkg/schema`): non-transport content
  failures, shared by ParseJSON today and JSONOf[T] in Phase 12.
- **`pkg/testprovider`**: scripted in-process `provider.Provider`
  for unit tests. `New`, `Responses`, `JSONResponses`, `Errors`,
  `Name`, `Capabilities` options; `Requests()`, `Reset()`,
  `Remaining()` introspection; goroutine-safe; `ErrScriptExhausted`
  on overrun.
- **`provider.WithDefaultRetry(inner)`**: one-line constructor for
  the common "sensible 429/5xx retry" case.
- **`provider.RetryPolicy`**: Go type alias for `RetryConfig` so
  both names refer to the same struct.
- **`docs/patterns/direct-provider.md`**: end-to-end guide for the
  one-prompt-one-response case with copy-paste skeleton, full typed-
  error catalog, retry composition, observability wiring, and
  testing patterns. Linked from `docs/README.md` ahead of RAG.

### Changed
- All four adapters (`providers/{anthropic,openai,google,bedrock}`)
  now return typed error wrappers via `provider.Classify` at every
  failure boundary. No caller-facing breakage.
- `pkg/provider/doc.go` rewritten with Errors and Retry sections so
  the package's godoc.org / pkg.go.dev landing answers \"how do I
  classify errors\" and \"how do I retry on 429\" without scrolling.

### Acceptance principle hits
- Rejected: a `Retry` field on every adapter's Config struct.
  Composition via decorator stays the canonical pattern.
- Rejected: re-prompt-on-failure inside `ParseJSON[T]`. Failure is
  signal; recovery via LLM call belongs in caller code.

## [0.1.1] - 2026-05-23

### Documentation
- README refreshed: roadmap shipped, explicit call for integrators.
- ROADMAP extended with Post-v1.0 phases (11–14), driven by the first
  integrator report from a real LangChain → galdor migration.

### Build
- Pin `require` directives across submodules to root `v0.1.0` so
  downstream installations resolve cleanly without local `replace`
  directives. Affects `examples/`, `providerset/`, `providers/*`,
  `memory/*`.

## [0.1.0] - 2026-05-19

First tagged release. Delivers Phases 0–10 of the roadmap, including:

- Provider abstraction with Anthropic, OpenAI, Google, and AWS Bedrock
  adapters; streaming, tool-calling normalization.
- Generics-based tool system (`pkg/tool`) and JSON Schema generation
  from Go structs.
- Graph runtime (`pkg/graph`) with conditional edges, checkpointing,
  interrupt/resume, and streaming events.
- Agent helpers: ReAct and Plan-and-Execute (`pkg/agent`).
- OpenTelemetry-native observability with embedded SQLite span store
  and `galdor scry` CLI.
- Self-hosted web UI (`galdor ui`) with run list, span tree, timeline,
  SSE live updates, and graph viewer.
- Memory & RAG: in-memory, SQLite, pgvector, and Qdrant backends;
  short-term `Window` with summarization; provider-backed embedders.
- Multi-agent: Supervisor + Swarm patterns (`pkg/council`); MCP client
  and server; A2A protocol.
- Eval framework with LLM-as-judge, Go scorers, versioned datasets,
  and CI integration.
- Replay engine and time-travel UI for reproducible debugging.
- Production hardening: retry/backoff, timeouts, panic recovery,
  structured logging, goroutine-leak audit, capability validation.

See [ROADMAP.md](ROADMAP.md) for the full surface delivered.

[Unreleased]: https://github.com/YasserCR/galdor/compare/v1.12.1...HEAD
[1.12.1]: https://github.com/YasserCR/galdor/compare/v1.12.0...v1.12.1
[1.12.0]: https://github.com/YasserCR/galdor/compare/v1.11.2...v1.12.0
[1.11.2]: https://github.com/YasserCR/galdor/compare/v1.11.1...v1.11.2
[1.11.1]: https://github.com/YasserCR/galdor/compare/v1.11.0...v1.11.1
[1.11.0]: https://github.com/YasserCR/galdor/compare/v1.10.0...v1.11.0
[1.10.0]: https://github.com/YasserCR/galdor/compare/v1.9.0...v1.10.0
[1.9.0]: https://github.com/YasserCR/galdor/compare/v1.8.0...v1.9.0
[1.8.0]: https://github.com/YasserCR/galdor/compare/v1.7.0...v1.8.0
[1.7.0]: https://github.com/YasserCR/galdor/compare/v1.6.0...v1.7.0
[1.6.0]: https://github.com/YasserCR/galdor/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/YasserCR/galdor/compare/v1.4.1...v1.5.0
[1.4.1]: https://github.com/YasserCR/galdor/compare/v1.4.0...v1.4.1
[1.4.0]: https://github.com/YasserCR/galdor/compare/v1.3.0...v1.4.0
[1.3.0]: https://github.com/YasserCR/galdor/compare/v1.2.2...v1.3.0
[1.2.2]: https://github.com/YasserCR/galdor/compare/v1.2.1...v1.2.2
[1.2.1]: https://github.com/YasserCR/galdor/compare/v1.2.0...v1.2.1
[1.2.0]: https://github.com/YasserCR/galdor/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/YasserCR/galdor/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/YasserCR/galdor/compare/v0.15.1...v1.0.0
[0.15.1]: https://github.com/YasserCR/galdor/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/YasserCR/galdor/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/YasserCR/galdor/compare/v0.13.0...v0.14.0
[0.13.0]: https://github.com/YasserCR/galdor/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/YasserCR/galdor/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/YasserCR/galdor/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/YasserCR/galdor/compare/v0.9.1...v0.10.0
[0.9.1]: https://github.com/YasserCR/galdor/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/YasserCR/galdor/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/YasserCR/galdor/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/YasserCR/galdor/compare/v0.6.2...v0.7.0
[0.6.2]: https://github.com/YasserCR/galdor/compare/v0.6.1...v0.6.2
[0.6.1]: https://github.com/YasserCR/galdor/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/YasserCR/galdor/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/YasserCR/galdor/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/YasserCR/galdor/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/YasserCR/galdor/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/YasserCR/galdor/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/YasserCR/galdor/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/YasserCR/galdor/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/YasserCR/galdor/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/YasserCR/galdor/releases/tag/v0.1.0
