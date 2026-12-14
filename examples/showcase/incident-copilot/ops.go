package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/YasserCR/galdor/pkg/tool"
)

// The ops platform is simulated: each scenario fixes what the metrics,
// deploys and logs say when the alert fires, and which action makes the
// service recover. The copilot reaches it over MCP, the way it would
// reach a platform team's real tool server.

// Scenario is the platform's state when an alert fires.
type Scenario struct {
	ID       string
	Alert    string
	Services map[string]Service
}

// Service is one service's state in a scenario.
type Service struct {
	Owner   string
	Metrics Metrics
	// Recovered is what the metrics read after Fix.
	Recovered Metrics
	Deploys   []Deploy // newest first
	Logs      []LogLine
	// Fix is the action that makes the service recover:
	// "rollback:<version>" or "flag:<name>".
	Fix string
}

// Metrics are a service's numbers over the last 15 minutes.
type Metrics struct {
	P99Ms     int     `json:"p99_ms"`
	ErrorRate float64 `json:"error_rate_pct"`
	MemoryPct int     `json:"memory_pct"`
	RPS       int     `json:"requests_per_second"`
}

// Deploy is one deploy of a service.
type Deploy struct {
	Version string `json:"version"`
	At      string `json:"at"`
	Change  string `json:"change"`
}

// LogLine is one error message and how often it appeared.
type LogLine struct {
	Count   int    `json:"count"`
	Message string `json:"message"`
}

var scenarios = []Scenario{
	{
		ID:    "bad-deploy",
		Alert: "checkout-api: p99 latency 2400 ms (SLO 800 ms) and 5xx rate 7.2% since 14:05 UTC.",
		Services: map[string]Service{
			"checkout-api": {
				Owner:     "checkout",
				Metrics:   Metrics{P99Ms: 2400, ErrorRate: 7.2, MemoryPct: 41, RPS: 310},
				Recovered: Metrics{P99Ms: 610, ErrorRate: 0.3, MemoryPct: 40, RPS: 318},
				Deploys: []Deploy{
					{"v2.31.0", "2026-12-14T14:02:00Z", "Add order notes field; set DB_POOL_SIZE from 50 to 5 to cut idle connections"},
					{"v2.30.4", "2026-12-12T10:15:00Z", "Fix currency rounding on refunds"},
					{"v2.30.3", "2026-12-09T16:40:00Z", "Upgrade HTTP router"},
				},
				Logs: []LogLine{
					{1840, "timeout acquiring connection from pool (size=5, waited 2s)"},
					{214, "POST /orders responded 503"},
					{12, "slow query orders_by_customer took 450ms"},
				},
				Fix: "rollback:v2.30.4",
			},
			"payments-gateway": {
				Owner:     "payments",
				Metrics:   Metrics{P99Ms: 180, ErrorRate: 0.1, MemoryPct: 52, RPS: 290},
				Recovered: Metrics{P99Ms: 180, ErrorRate: 0.1, MemoryPct: 52, RPS: 290},
				Deploys:   []Deploy{{"v9.4.1", "2026-12-01T08:00:00Z", "Rotate card network certificates"}},
			},
		},
	},
	{
		ID:    "payments-outage",
		Alert: "checkout-api: 5xx rate 12.5% (SLO 1%) since 09:40 UTC.",
		Services: map[string]Service{
			"checkout-api": {
				Owner:     "checkout",
				Metrics:   Metrics{P99Ms: 950, ErrorRate: 12.5, MemoryPct: 39, RPS: 305},
				Recovered: Metrics{P99Ms: 420, ErrorRate: 0.4, MemoryPct: 39, RPS: 305},
				Deploys: []Deploy{
					{"v2.30.4", "2026-12-12T10:15:00Z", "Fix currency rounding on refunds"},
					{"v2.30.3", "2026-12-09T16:40:00Z", "Upgrade HTTP router"},
				},
				Logs: []LogLine{
					{3120, "charge failed: payments-gateway responded 503 Service Unavailable"},
					{3098, "POST /orders responded 502"},
				},
				Fix: "flag:payments_fallback_queue",
			},
			"payments-gateway": {
				Owner:     "payments",
				Metrics:   Metrics{P99Ms: 4100, ErrorRate: 64, MemoryPct: 71, RPS: 288},
				Recovered: Metrics{P99Ms: 4100, ErrorRate: 64, MemoryPct: 71, RPS: 288},
				Deploys:   []Deploy{{"v9.5.0", "2026-12-14T09:31:00Z", "Migrate card vault to new cluster"}},
				Logs:      []LogLine{{5210, "card vault connection refused"}},
			},
		},
	},
	{
		ID:    "memory-leak",
		Alert: "search-api: p99 latency 1900 ms (SLO 400 ms) and 5xx rate 4.1% since 16:20 UTC.",
		Services: map[string]Service{
			"search-api": {
				Owner:     "discovery",
				Metrics:   Metrics{P99Ms: 1900, ErrorRate: 4.1, MemoryPct: 97, RPS: 820},
				Recovered: Metrics{P99Ms: 240, ErrorRate: 0.2, MemoryPct: 48, RPS: 826},
				Deploys: []Deploy{
					{"v5.8.0", "2026-12-14T16:05:00Z", "Cache query embeddings in memory to speed up repeat searches"},
					{"v5.7.2", "2026-12-10T11:20:00Z", "Tune ranking weights"},
				},
				Logs: []LogLine{
					{920, "GC pause 1.2s"},
					{410, "container memory at 97% of limit"},
					{150, "OOMKilled, restarting"},
				},
				Fix: "rollback:v5.7.2",
			},
		},
	},
}

func scenarioByID(id string) (Scenario, bool) {
	for _, s := range scenarios {
		if s.ID == id {
			return s, true
		}
	}
	return Scenario{}, false
}

func scenarioByAlert(alert string) (Scenario, bool) {
	for _, s := range scenarios {
		if s.Alert == alert {
			return s, true
		}
	}
	return Scenario{}, false
}

// Platform is one run's simulated ops platform. Its write tools change
// its state, and it keeps a log of every write action that ran.
type Platform struct {
	mu       sync.Mutex
	services map[string]Service
	fixed    map[string]bool
	actions  []string
}

// NewPlatform starts a platform in the state of s.
func NewPlatform(s Scenario) *Platform {
	services := make(map[string]Service, len(s.Services))
	for name, svc := range s.Services {
		services[name] = svc
	}
	return &Platform{services: services, fixed: map[string]bool{}}
}

// Actions returns the write actions that ran, in order.
func (p *Platform) Actions() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.actions)
}

func (p *Platform) service(name string) (Service, error) {
	svc, ok := p.services[name]
	if !ok {
		names := make([]string, 0, len(p.services))
		for n := range p.services {
			names = append(names, n)
		}
		slices.Sort(names)
		return Service{}, fmt.Errorf("unknown service %q; known services: %s", name, strings.Join(names, ", "))
	}
	return svc, nil
}

// team reports an error unless a service in the scenario is run by the
// team named, the way a paging system knows only the teams that have an
// on-call rotation.
func (p *Platform) team(name string) error {
	var teams []string
	for _, svc := range p.services {
		if svc.Owner == name {
			return nil
		}
		if !slices.Contains(teams, svc.Owner) {
			teams = append(teams, svc.Owner)
		}
	}
	slices.Sort(teams)
	return fmt.Errorf("unknown team %q; teams with an on-call rotation: %s", name, strings.Join(teams, ", "))
}

type serviceIn struct {
	Service string `json:"service" jsonschema:"description=Service name such as checkout-api"`
}

type metricsOut struct {
	Service string `json:"service"`
	Window  string `json:"window"`
	Metrics
}

type deploysOut struct {
	Service string   `json:"service"`
	Current string   `json:"current_version"`
	Deploys []Deploy `json:"deploys"`
}

type logsIn struct {
	Service string `json:"service" jsonschema:"description=Service name"`
	Query   string `json:"query,omitempty" jsonschema:"description=Only lines containing this text"`
}

type logsOut struct {
	Service string    `json:"service"`
	Lines   []LogLine `json:"lines"`
}

type rollbackIn struct {
	Service   string `json:"service" jsonschema:"description=Service to roll back"`
	ToVersion string `json:"to_version" jsonschema:"description=Version to return to"`
}

type flagIn struct {
	Flag    string `json:"flag" jsonschema:"description=Feature flag name"`
	Enabled bool   `json:"enabled"`
}

type pageIn struct {
	Team    string `json:"team" jsonschema:"description=Team to page"`
	Summary string `json:"summary" jsonschema:"description=What the team needs to know"`
}

type actionOut struct {
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// Tools returns the platform's tools: three that read, and three that
// change something (rollback_deploy, set_feature_flag, page_team).
func (p *Platform) Tools() (*tool.Registry, error) {
	metrics, err := tool.NewTool("get_metrics",
		"Current p99 latency, 5xx rate, memory use and traffic of a service over the last 15 minutes.",
		func(_ context.Context, in serviceIn) (metricsOut, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			svc, serr := p.service(in.Service)
			if serr != nil {
				return metricsOut{}, serr
			}
			m := svc.Metrics
			if p.fixed[in.Service] {
				m = svc.Recovered
			}
			return metricsOut{Service: in.Service, Window: "last 15 minutes", Metrics: m}, nil
		})
	if err != nil {
		return nil, err
	}
	deploys, err := tool.NewTool("list_deploys",
		"Recent deploys of a service, newest first, with what each one changed.",
		func(_ context.Context, in serviceIn) (deploysOut, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			svc, serr := p.service(in.Service)
			if serr != nil {
				return deploysOut{}, serr
			}
			return deploysOut{Service: in.Service, Current: svc.Deploys[0].Version, Deploys: svc.Deploys}, nil
		})
	if err != nil {
		return nil, err
	}
	logs, err := tool.NewTool("search_logs",
		"The most frequent error lines a service logged in the last 15 minutes.",
		func(_ context.Context, in logsIn) (logsOut, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			svc, serr := p.service(in.Service)
			if serr != nil {
				return logsOut{}, serr
			}
			out := logsOut{Service: in.Service, Lines: []LogLine{}}
			if p.fixed[in.Service] {
				return out, nil
			}
			for _, l := range svc.Logs {
				if in.Query == "" || strings.Contains(strings.ToLower(l.Message), strings.ToLower(in.Query)) {
					out.Lines = append(out.Lines, l)
				}
			}
			return out, nil
		})
	if err != nil {
		return nil, err
	}
	rollback, err := tool.NewTool("rollback_deploy",
		"Roll a service back to an earlier version. Needs a person's approval.",
		func(_ context.Context, in rollbackIn) (actionOut, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			svc, serr := p.service(in.Service)
			if serr != nil {
				return actionOut{}, serr
			}
			if !slices.ContainsFunc(svc.Deploys[1:], func(d Deploy) bool { return d.Version == in.ToVersion }) {
				return actionOut{}, fmt.Errorf("%s was never deployed before the current version of %s", in.ToVersion, in.Service)
			}
			p.actions = append(p.actions, fmt.Sprintf("rollback_deploy %s %s", in.Service, in.ToVersion))
			if svc.Fix == "rollback:"+in.ToVersion {
				p.fixed[in.Service] = true
			}
			return actionOut{Status: "done", Detail: fmt.Sprintf("%s now runs %s", in.Service, in.ToVersion)}, nil
		})
	if err != nil {
		return nil, err
	}
	flag, err := tool.NewTool("set_feature_flag",
		"Turn a feature flag on or off for every storefront service. Needs a person's approval.",
		func(_ context.Context, in flagIn) (actionOut, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			state := "off"
			if in.Enabled {
				state = "on"
			}
			p.actions = append(p.actions, fmt.Sprintf("set_feature_flag %s %s", in.Flag, state))
			for name, svc := range p.services {
				if in.Enabled && svc.Fix == "flag:"+in.Flag {
					p.fixed[name] = true
				}
			}
			return actionOut{Status: "done", Detail: fmt.Sprintf("%s is %s", in.Flag, state)}, nil
		})
	if err != nil {
		return nil, err
	}
	page, err := tool.NewTool("page_team",
		"Page a team's on-call engineer with a summary of the incident.",
		func(_ context.Context, in pageIn) (actionOut, error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if err := p.team(in.Team); err != nil {
				return actionOut{}, err
			}
			p.actions = append(p.actions, "page_team "+in.Team)
			return actionOut{Status: "paged", Detail: "the " + in.Team + " on-call engineer was paged"}, nil
		})
	if err != nil {
		return nil, err
	}
	return tool.NewRegistry(metrics, deploys, logs, rollback, flag, page)
}
