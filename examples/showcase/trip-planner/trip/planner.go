package trip

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/a2a"
	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/council"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/tool"
)

// dailyCost is a mid-range traveler's spending per day, in US dollars.
type dailyCost struct {
	City      string `json:"city"`
	Lodging   int    `json:"lodging_usd"`
	Food      int    `json:"food_usd"`
	Transport int    `json:"transport_usd"`
	Total     int    `json:"total_usd"`
}

var costs = []dailyCost{
	{"Lisbon", 95, 40, 12, 147},
	{"Oslo", 170, 75, 20, 265},
	{"Tokyo", 120, 45, 15, 180},
	{"Mexico City", 70, 30, 8, 108},
}

type costIn struct {
	City string `json:"city" jsonschema:"description=City name such as Lisbon"`
}

func costTool() (tool.AnyTool, error) {
	return tool.NewTool("daily_costs",
		"What a mid-range traveler spends per day in a city, in US dollars: lodging, food, local transport and total.",
		func(_ context.Context, in costIn) (dailyCost, error) {
			for _, c := range costs {
				if strings.EqualFold(c.City, in.City) {
					return c, nil
				}
			}
			return dailyCost{}, fmt.Errorf("no cost data for %s; covered cities: %s", in.City, strings.Join(Cities, ", "))
		})
}

const budgetPrompt = `You are a budget agent for travelers. Look daily costs up with daily_costs; never guess them.
Reply in two sentences at most: the cost per day with its parts, then the total for the trip's length.`

// PlannerConfig configures the planner.
type PlannerConfig struct {
	Provider provider.Provider
	Model    string
	// WeatherURL is the weather agent's A2A endpoint.
	WeatherURL string
	Tracer     trace.Tracer
	// OnStatus, when set, receives the weather agent's status messages
	// as they stream in.
	OnStatus func(string)
}

// Plan answers a travel request. A council supervisor delegates to two
// workers: the remote weather agent, over A2A, and a local budget agent.
// It returns the answer and the supervisor's delegations.
func Plan(ctx context.Context, cfg PlannerConfig, request string) (string, []council.WorkerInvocation, error) {
	prov := observability.InstrumentProvider(cfg.Provider, cfg.Tracer, observability.WithCaptureContent(true))

	weather := a2a.NewClient(cfg.WeatherURL, a2a.WithHTTPClient(TracingClient(cfg.Tracer, "weather")))
	budget, err := budgetAgent(prov, cfg.Model, cfg.Tracer)
	if err != nil {
		return "", nil, err
	}

	sup, err := council.NewSupervisor(council.SupervisorConfig{
		Provider: prov,
		Model:    cfg.Model,
		MaxHops:  4,
		Workers: []council.Worker{
			{
				Name:        "weather",
				Description: "A remote agent that knows the typical weather of a city in a month, and what to pack.",
				Run: func(ctx context.Context, task string) (string, error) {
					return askRemote(ctx, weather, task, cfg.OnStatus)
				},
			},
			{
				Name:        "budget",
				Description: "Estimates what a trip costs per day and in total, in US dollars.",
				Run:         budget,
			},
		},
	})
	if err != nil {
		return "", nil, err
	}
	final, err := sup.InvokeWith(ctx, council.SupervisorState{Input: request}, graph.RunOptions[council.SupervisorState]{
		Hooks: observability.TraceHooks[council.SupervisorState](cfg.Tracer,
			observability.AsAgent("trip-planner", "Plans trips with a remote weather agent and a budget agent")),
	})
	if err != nil {
		return "", nil, err
	}
	return final.Final, final.History, nil
}

// askRemote sends task to a remote A2A agent and returns the text of the
// artifacts it produces, passing its status messages to onStatus.
func askRemote(ctx context.Context, c *a2a.Client, task string, onStatus func(string)) (string, error) {
	var out []string
	for ev, err := range c.SendStreamingMessage(ctx, a2a.SendMessageRequest{Message: a2a.UserText(task)}) {
		if err != nil {
			return "", err
		}
		switch {
		case ev.StatusUpdate != nil:
			st := ev.StatusUpdate.Status
			if st.Message != nil && onStatus != nil {
				onStatus(st.Message.Text())
			}
			if st.State == a2a.TaskStateFailed || st.State == a2a.TaskStateRejected {
				return "", fmt.Errorf("remote agent: task %s", strings.ToLower(strings.TrimPrefix(string(st.State), "TASK_STATE_")))
			}
		case ev.ArtifactUpdate != nil:
			for _, p := range ev.ArtifactUpdate.Artifact.Parts {
				out = append(out, p.Text)
			}
		case ev.Task != nil:
			for _, a := range ev.Task.Artifacts {
				for _, p := range a.Parts {
					out = append(out, p.Text)
				}
			}
		}
	}
	if len(out) == 0 {
		return "", errors.New("remote agent returned no answer")
	}
	return strings.Join(out, ""), nil
}

func budgetAgent(prov provider.Provider, model string, tracer trace.Tracer) (func(context.Context, string) (string, error), error) {
	t, err := costTool()
	if err != nil {
		return nil, err
	}
	reg, err := tool.NewRegistry(t)
	if err != nil {
		return nil, err
	}
	if reg, err = observability.InstrumentRegistry(reg, tracer); err != nil {
		return nil, err
	}
	cfg := agent.Config{Provider: prov, Model: model, Tools: reg, MaxIterations: 4}
	if _, err := agent.NewReAct(cfg); err != nil {
		return nil, err
	}
	return func(ctx context.Context, task string) (string, error) {
		return agent.Run(ctx, cfg, task, budgetPrompt)
	}, nil
}
