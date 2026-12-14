package trip

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/YasserCR/galdor/pkg/a2a"
	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// climate is a month's typical weather in a city.
type climate struct {
	City     string `json:"city"`
	Month    string `json:"month"`
	HighC    int    `json:"avg_high_c"`
	LowC     int    `json:"avg_low_c"`
	RainDays int    `json:"rain_days"`
	Summary  string `json:"summary"`
}

var climates = []climate{
	{"Lisbon", "March", 17, 10, 9, "mild, with showers"},
	{"Lisbon", "July", 28, 18, 1, "hot and dry"},
	{"Lisbon", "December", 15, 8, 11, "cool and wet"},
	{"Oslo", "March", 3, -4, 7, "cold, snow possible"},
	{"Oslo", "July", 22, 13, 10, "mild, long days"},
	{"Oslo", "December", 0, -5, 12, "freezing, short days"},
	{"Tokyo", "March", 14, 5, 10, "cool, cherry blossoms late in the month"},
	{"Tokyo", "July", 30, 23, 11, "hot and humid, rainy season ending"},
	{"Tokyo", "December", 12, 3, 4, "cold and dry"},
	{"Mexico City", "March", 26, 9, 2, "warm days, cool nights, dry"},
	{"Mexico City", "July", 23, 12, 24, "afternoon storms most days"},
	{"Mexico City", "December", 22, 6, 2, "dry, cold mornings"},
}

// Cities and Months are what the climate table covers.
var (
	Cities = []string{"Lisbon", "Oslo", "Tokyo", "Mexico City"}
	Months = []string{"March", "July", "December"}
)

type climateIn struct {
	City  string `json:"city" jsonschema:"description=City name such as Lisbon"`
	Month string `json:"month" jsonschema:"description=Month name such as March"`
}

func climateTool() (tool.AnyTool, error) {
	return tool.NewTool("typical_weather",
		"Typical weather of a city in a month: average high and low in °C, rainy days, and a summary.",
		func(_ context.Context, in climateIn) (climate, error) {
			for _, c := range climates {
				if strings.EqualFold(c.City, in.City) && strings.EqualFold(c.Month, in.Month) {
					return c, nil
				}
			}
			return climate{}, fmt.Errorf("no climate data for %s in %s; covered cities: %s; months: %s",
				in.City, in.Month, strings.Join(Cities, ", "), strings.Join(Months, ", "))
		})
}

const weatherPrompt = `You are a weather agent. Answer questions about the weather a traveler should expect.
Look the numbers up with typical_weather; never guess them. Reply in two sentences at most: the numbers, then what to pack.`

// WeatherConfig configures the weather agent.
type WeatherConfig struct {
	Provider provider.Provider
	Model    string
	// URL is where the agent is served; it goes on the agent card.
	URL    string
	Tracer trace.Tracer
}

// NewWeather returns the weather agent as an A2A server.
func NewWeather(cfg WeatherConfig) (*a2a.Server, error) {
	t, err := climateTool()
	if err != nil {
		return nil, err
	}
	reg, err := tool.NewRegistry(t)
	if err != nil {
		return nil, err
	}
	if reg, err = observability.InstrumentRegistry(reg, cfg.Tracer); err != nil {
		return nil, err
	}
	r, err := agent.NewReAct(agent.Config{
		Provider:      observability.InstrumentProvider(cfg.Provider, cfg.Tracer, observability.WithCaptureContent(true)),
		Model:         cfg.Model,
		Tools:         reg,
		MaxIterations: 4,
	})
	if err != nil {
		return nil, err
	}

	card := a2a.AgentCard{
		Name:        "weather",
		Description: "Typical weather for a city and month, and what to pack.",
		Version:     "1.0.0",
		SupportedInterfaces: []a2a.AgentInterface{{
			URL: cfg.URL, ProtocolBinding: a2a.BindingJSONRPC, ProtocolVersion: a2a.ProtocolVersion,
		}},
		Capabilities:       a2a.AgentCapabilities{Streaming: true},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
		Skills: []a2a.AgentSkill{{
			ID:          "typical-weather",
			Name:        "Typical weather",
			Description: "What the weather is usually like in a city in a given month.",
			Tags:        []string{"weather", "travel"},
			Examples:    []string{"What is Lisbon like in March?"},
		}},
	}
	hooks := observability.TraceHooks[agent.State](cfg.Tracer, observability.AsAgent("weather", card.Description))

	srv := a2a.NewServer(card, a2a.HandlerFunc(func(ctx context.Context, t *a2a.Task) error {
		question := t.History[len(t.History)-1].Text()
		status := a2a.AgentText("Looking up the typical weather.")
		t.SetStatus(a2a.TaskStateWorking, &status)

		final, err := r.InvokeWith(ctx, agent.State{Messages: []schema.Message{
			schema.SystemMessage(weatherPrompt),
			schema.UserMessage(question),
		}}, graph.RunOptions[agent.State]{Hooks: hooks})
		if err != nil {
			return err
		}
		t.AddArtifact(a2a.Artifact{Name: "weather", Parts: []a2a.Part{a2a.TextPart(final.FinalText)}})
		t.SetStatus(a2a.TaskStateCompleted, nil)
		return nil
	}))
	// Continue the planner's trace: its client sends the trace context
	// with every call, so this agent's spans join the planner's trace.
	srv.Tracer = cfg.Tracer
	return srv, nil
}

// mentioned returns the first of names that text mentions.
func mentioned(text string, names []string) string {
	i := slices.IndexFunc(names, func(n string) bool {
		return strings.Contains(strings.ToLower(text), strings.ToLower(n))
	})
	if i < 0 {
		return ""
	}
	return names[i]
}
