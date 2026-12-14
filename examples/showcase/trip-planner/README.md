# trip-planner

Two agents in two processes. The planner answers travel requests. It
asks a weather agent, which runs as a separate server, over A2A, and a
local budget agent. Both processes trace into one file, and the
dashboard shows the request as a single trace across them.

```
planner process                          weather process
┌─────────────────────────────┐   A2A   ┌──────────────────────────┐
│ council supervisor          │ ──────▶ │ A2A server               │
│  ├─ weather (A2A client)    │         │  └─ ReAct agent          │
│  └─ budget  (ReAct agent)   │         │      └─ typical_weather  │
└─────────────────────────────┘         └──────────────────────────┘
           both processes write their spans to traces.db
```

## Run it

From this directory, in two terminals:

```bash
go run ./weather                                  # serves on 127.0.0.1:9101
go run ./planner "Plan 5 days in Oslo in December."
```

The planner prints the weather agent's status messages as they stream
in, the supervisor's delegations, and the answer. Then:

```bash
galdor ui --db traces.db
```

The request is one run: the supervisor's decisions, the A2A call, the
weather agent's server span, its model and tool calls, and the budget
agent's, all in one tree.

The data covers Lisbon, Oslo, Tokyo and Mexico City, in March, July and
December. With no configuration both agents run on a scripted model. To
run them on a real model, set `LLM_PROVIDER`, `LLM_API_KEY` and
`LLM_MODEL` in both terminals. The two processes may use different
models.

## Pieces

| File | What it does |
|---|---|
| `weather/main.go` | Serves the weather agent. Its card is at `/.well-known/agent-card.json`. |
| `planner/main.go` | Runs one request through the planner. |
| `trip/weather.go` | The weather agent: a ReAct agent with one tool, behind `a2a.NewServer`. It reports a status while it works, then returns its answer as an artifact. |
| `trip/planner.go` | The planner: a `council` supervisor with two workers. The weather worker calls the remote agent with `SendStreamingMessage`. |
| `trip/tracing.go` | Trace propagation: the A2A client's HTTP transport sends the W3C `traceparent` header, and the server's middleware continues the trace from it. |
| `trip/trip_test.go` | Runs both agents over HTTP, each with its own tracer provider, and checks that every span lands in the planner's trace. |

## Trace propagation

`a2a.Client` takes any `*http.Client` (`a2a.WithHTTPClient`), and
`a2a.Server` is an `http.Handler`, so propagation is a transport on one
side and a middleware on the other:

```go
weather := a2a.NewClient(url, a2a.WithHTTPClient(trip.TracingClient(tracer, "weather")))

http.Handle("/", trip.Traced(tracer, "a2a serve", a2a.NewServer(card, handler)))
```

The server hands each task's handler a context derived from the
request, so the agent run inside it joins the caller's trace.

To send the spans to an OpenTelemetry backend instead of the SQLite
file, replace `trip.Tracing` with a tracer provider that uses an OTLP
exporter. The propagation code stays the same.
