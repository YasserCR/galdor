// Command incident-copilot works a production alert the way an on-call
// engineer would: it reads the runbooks, gathers evidence from the ops
// platform, asks a person before it changes anything, and writes an
// incident report.
//
// It combines an OKF runbook bundle, ops tools reached over MCP, tool
// approvals, OpenTelemetry traces, an AG-UI endpoint, and an eval set
// that runs in CI from a replay fixture.
//
//	go run .                          # work the bad-deploy incident in the terminal
//	go run . -incident payments-outage
//	go run . -serve 127.0.0.1:8080    # serve the copilot to an AG-UI front end
//	go run . -eval                    # run the eval set
//	go run . -record                  # run the eval set and save its model calls
//
// It runs on a scripted model unless LLM_PROVIDER and LLM_MODEL are set.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/agui"
	"github.com/YasserCR/galdor/pkg/eval"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

func main() {
	incident := flag.String("incident", "bad-deploy", "scenario to simulate: bad-deploy, payments-outage or memory-leak")
	yes := flag.Bool("yes", false, "approve every write action without asking")
	serve := flag.String("serve", "", "serve the copilot as an AG-UI endpoint on this address")
	opsURL := flag.String("ops-mcp", "", "take the ops tools from this MCP server instead of the simulated platform")
	traces := flag.String("traces", "traces.db", "SQLite file for traces; empty to turn tracing off (not used by -eval or -record)")
	runEval := flag.Bool("eval", false, "run the eval set and print its report")
	record := flag.Bool("record", false, "run the eval set and save its model calls to "+fixturePath)
	flag.Parse()
	if *runEval || *record {
		var set []string
		flag.Visit(func(f *flag.Flag) { set = append(set, f.Name) })
		if err := checkEvalFlags(set); err != nil {
			log.Fatal(err)
		}
	}

	ctx := context.Background()
	if err := run(ctx, *incident, *yes, *serve, *opsURL, *traces, *runEval, *record); err != nil {
		log.Fatal(err)
	}
}

// checkEvalFlags rejects flags that -eval and -record do not use, given
// the names of the flags set on the command line. The eval runs every
// case's own scenario, approval and simulated platform, without
// tracing, so a flag that sets one of those would be ignored.
func checkEvalFlags(set []string) error {
	var unused []string
	for _, name := range set {
		if name != "eval" && name != "record" {
			unused = append(unused, "-"+name)
		}
	}
	switch len(unused) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("%s does not apply to -eval or -record: each case sets its own scenario and approval, and the eval does not trace", unused[0])
	default:
		return fmt.Errorf("%s do not apply to -eval or -record: each case sets its own scenario and approval, and the eval does not trace", strings.Join(unused, ", "))
	}
}

func run(ctx context.Context, incident string, yes bool, serve, opsURL, traces string, runEval, record bool) error {
	prov, model, err := kit.Model(scripted)
	if err != nil {
		return err
	}

	if runEval || record {
		return evaluate(ctx, prov, model, record)
	}

	sc, ok := scenarioByID(incident)
	if !ok {
		return fmt.Errorf("unknown incident %q", incident)
	}

	tracer, shutdown, err := tracing(traces)
	if err != nil {
		return err
	}
	defer shutdown()

	cop, err := NewCopilot(ctx, Options{
		Provider: observability.InstrumentProvider(prov, tracer, observability.WithCaptureContent(true)),
		Model:    model,
		Scenario: sc,
		OpsURL:   opsURL,
		Wrap: func(r *tool.Registry) (*tool.Registry, error) {
			return observability.InstrumentRegistry(r, tracer)
		},
	})
	if err != nil {
		return err
	}
	defer func() { _ = cop.Close() }()

	if serve != "" {
		return serveAGUI(cop, serve)
	}
	return workInTerminal(ctx, cop, sc.Alert, yes, tracer, traces)
}

// workInTerminal works one alert, asking for approvals on the terminal.
func workInTerminal(ctx context.Context, cop *Copilot, alert string, yes bool, tracer trace.Tracer, traces string) error {
	stdin := bufio.NewReader(os.Stdin)
	cfg := cop.Agent
	cfg.Approve = func(_ context.Context, call schema.ToolCall) (agent.Approval, error) {
		fmt.Printf("\n  approval needed: %s %s\n", call.Name, call.Arguments)
		if yes {
			fmt.Println("  approved (-yes)")
			return agent.Approval{Approved: true}, nil
		}
		fmt.Print("  approve? [y/N] ")
		line, err := stdin.ReadString('\n')
		if err != nil && !errors.Is(err, os.ErrClosed) && line == "" {
			return agent.Approval{Reason: "no answer"}, nil
		}
		if strings.EqualFold(strings.TrimSpace(line), "y") {
			return agent.Approval{Approved: true}, nil
		}
		return agent.Approval{Reason: "the on-call engineer said no"}, nil
	}

	r, err := agent.NewReAct(cfg)
	if err != nil {
		return err
	}
	fmt.Println("alert:", alert)
	final, err := r.InvokeWith(ctx, agent.State{Messages: []schema.Message{
		schema.SystemMessage(systemPrompt),
		schema.UserMessage(alert),
	}}, graph.RunOptions[agent.State]{
		Hooks: observability.TraceHooks[agent.State](tracer, observability.AsAgent("incident-copilot", "Works storefront alerts")),
	})
	if err != nil {
		return err
	}

	fmt.Println("\ntools called:")
	for _, m := range final.Messages {
		for _, c := range m.ToolCalls {
			fmt.Printf("  %s %s\n", c.Name, c.Arguments)
		}
	}
	fmt.Printf("\n%s\n", final.FinalText)
	if cop.Platform != nil {
		fmt.Println("\nactions that ran:", strings.Join(cop.Platform.Actions(), "; "))
	}
	fmt.Printf("tokens: %d in, %d out\n", final.Usage.InputTokens, final.Usage.OutputTokens)
	if traces != "" {
		fmt.Printf("\ntrace saved to %s; browse it with: galdor ui --db %s\n", traces, traces)
	}
	return nil
}

// serveAGUI serves the copilot to AG-UI front ends. Write actions end
// the run with an interrupt; the front end resumes it with the person's
// decision.
func serveAGUI(cop *Copilot, addr string) error {
	h, err := agui.NewHandler(agui.Config{Agent: cop.Agent, System: []string{systemPrompt}})
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("POST /agent", h)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("AG-UI endpoint: http://%s/agent\n", addr)
	return srv.ListenAndServe()
}

// evaluate runs the eval set and prints its report. With record, it
// saves the model calls as the fixture the tests replay.
func evaluate(ctx context.Context, prov provider.Provider, model string, record bool) error {
	ds, err := eval.LoadDataset(datasetPath)
	if err != nil {
		return err
	}
	var rec *kit.Recorder
	if record {
		rec = kit.Record(prov)
		prov = rec
	}
	cfg := evalConfig(prov, model, ds)
	if record {
		cfg.Parallel = 1 // a fixture in a stable order diffs cleanly
	}
	report, err := eval.Run(ctx, cfg)
	if err != nil {
		return err
	}
	report.PrintSummary(os.Stdout)
	printFailures(report)
	if !report.Meets(1) {
		if record {
			return errors.New("some cases failed; the fixture was not saved")
		}
		return errors.New("some cases failed")
	}
	if record {
		note := fmt.Sprintf("%s run of %s@%s", model, ds.Name, ds.Version)
		if err := rec.Save(fixturePath, note); err != nil {
			return err
		}
		fmt.Printf("saved %d model calls to %s\n", rec.Len(), fixturePath)
	}
	return nil
}

// tracing exports spans to a SQLite file the galdor dashboard reads.
func tracing(path string) (trace.Tracer, func(), error) {
	if path == "" {
		return noop.NewTracerProvider().Tracer(""), func() {}, nil
	}
	exp, err := observability.NewSQLiteExporter(path)
	if err != nil {
		return nil, nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp))
	return tp.Tracer("incident-copilot"), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tp.Shutdown(ctx)
	}, nil
}

// printFailures prints why each failing scorer failed.
func printFailures(r *eval.Report) {
	for _, c := range r.Cases {
		for name, sc := range c.Scores {
			if !sc.Pass {
				fmt.Printf("  %s / %s: %s\n", c.Case.ID, name, sc.Explanation)
			}
		}
		if c.Err != "" {
			fmt.Printf("  %s: %s\n", c.Case.ID, c.Err)
		}
	}
}
