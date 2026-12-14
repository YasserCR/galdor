package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/YasserCR/galdor/memory/okf"
	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/mcp"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

//go:embed runbooks
var runbooksFS embed.FS

// systemPrompt tells the model how to work an incident.
const systemPrompt = `You are the on-call copilot for the storefront platform. An alert has fired; work it the way the runbooks say.

1. Find the procedure with okf_search and read it, and the affected service's page, with read_concept.
2. Gather evidence with the ops tools: get_metrics, list_deploys, search_logs.
3. Act as the procedure says. rollback_deploy and set_feature_flag go to a person for approval: ask for one only when the evidence supports it. If a person denies an action, do not try another write action in its place.
4. Finish with a short report in this shape:

**Root cause:** one sentence.
**Evidence:** the numbers, deploys and log lines that show it.
**Action taken:** what ran, what was denied, who was paged.
**Status:** recovered, mitigated, or handed off.`

// writeTools are the tools that need a person's approval.
var writeTools = []string{"rollback_deploy", "set_feature_flag"}

// Copilot is an agent configured to work incidents, and the platform
// it works on.
type Copilot struct {
	// Agent is ready to run once Approve is set, or as it is for a
	// caller that collects approvals itself (the AG-UI endpoint).
	Agent agent.Config
	// Platform is nil when the ops tools come from an external server.
	Platform *Platform

	closers []func() error
}

// Options configures NewCopilot.
type Options struct {
	Provider provider.Provider
	Model    string
	// Scenario sets up the simulated platform. Ignored when OpsURL is set.
	Scenario Scenario
	// OpsURL is an external MCP server to take the ops tools from. When
	// empty, the simulated platform is served over MCP on a loopback port.
	OpsURL string
	// Wrap, when set, is applied to the tool registry, for example to
	// trace each tool call.
	Wrap func(*tool.Registry) (*tool.Registry, error)
}

// NewCopilot connects to the ops tools over MCP, loads the runbooks and
// builds the agent.
func NewCopilot(ctx context.Context, o Options) (*Copilot, error) {
	c := &Copilot{}
	url := o.OpsURL
	if url == "" {
		c.Platform = NewPlatform(o.Scenario)
		served, err := c.serveOps(ctx)
		if err != nil {
			return nil, err
		}
		url = served
	}

	transport, err := mcp.NewStreamableHTTPClientTransport(url)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	client := mcp.NewClient(transport, mcp.WithClientInfo(mcp.ClientInfo{Name: "incident-copilot", Version: "1.0"}))
	c.closers = append(c.closers, client.Close)
	ops, err := client.AsRegistry(ctx)
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("list ops tools: %w", err)
	}

	knowledge, err := c.knowledgeTools(ctx)
	if err != nil {
		_ = c.Close()
		return nil, err
	}

	reg, err := tool.NewRegistry(append(knowledge, ops.Tools()...)...)
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	if o.Wrap != nil {
		if reg, err = o.Wrap(reg); err != nil {
			_ = c.Close()
			return nil, err
		}
	}

	c.Agent = agent.Config{
		Provider:      o.Provider,
		Model:         o.Model,
		Tools:         reg,
		MaxIterations: 16,
		NeedsApproval: func(call schema.ToolCall) bool { return slices.Contains(writeTools, call.Name) },
	}
	return c, nil
}

// Close stops the ops server and closes the MCP client.
func (c *Copilot) Close() error {
	var errs []error
	for i := len(c.closers) - 1; i >= 0; i-- {
		errs = append(errs, c.closers[i]())
	}
	c.closers = nil
	return errors.Join(errs...)
}

// serveOps serves the simulated platform's tools over MCP on a loopback
// port and returns the server's URL.
func (c *Copilot) serveOps(ctx context.Context) (string, error) {
	reg, err := c.Platform.Tools()
	if err != nil {
		return "", err
	}
	transport := mcp.NewStreamableHTTPTransport("127.0.0.1:0")
	addr, ok := mcp.StreamableHTTPTransportAddr(transport)
	if !ok {
		return "", errors.New("ops server: no address")
	}
	srv := mcp.NewServer(reg, mcp.ServerInfo{Name: "ops-platform", Version: "1.0"})
	srv.Instructions = "Read and change the storefront's services."

	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, transport)
	}()
	c.closers = append(c.closers, func() error {
		cancel()
		<-done
		return nil
	})
	return "http://" + addr, nil
}

type readIn struct {
	ID string `json:"id" jsonschema:"description=Concept ID from okf_search or okf_browse such as procedures/rollback"`
}

type readOut struct {
	ID    string   `json:"id"`
	Type  string   `json:"type"`
	Title string   `json:"title"`
	Body  string   `json:"body"`
	Links []string `json:"links,omitempty"`
}

// knowledgeTools loads the runbooks bundle and returns the tools that
// search, browse and read it.
func (c *Copilot) knowledgeTools(ctx context.Context) ([]tool.AnyTool, error) {
	bundle, err := okf.LoadBundleFS(runbooksFS, "runbooks")
	if err != nil {
		return nil, fmt.Errorf("load runbooks: %w", err)
	}
	store, err := okf.NewStore(ctx, okf.ChunkConcepts(bundle.Documents()))
	if err != nil {
		return nil, err
	}
	c.closers = append(c.closers, store.Close)

	search, err := okf.NewSearchTool(store)
	if err != nil {
		return nil, err
	}
	browse, err := okf.NewBrowseTool(bundle)
	if err != nil {
		return nil, err
	}
	read, err := tool.NewTool("read_concept",
		"Read one concept of the runbooks bundle in full: its body and the concepts it links to.",
		func(_ context.Context, in readIn) (readOut, error) {
			concept, ok := bundle.Lookup(strings.TrimSuffix(in.ID, ".md"))
			if !ok {
				return readOut{}, fmt.Errorf("no concept %q; find IDs with okf_search or okf_browse", in.ID)
			}
			return readOut{
				ID:    concept.ID,
				Type:  concept.Type,
				Title: concept.Title,
				Body:  concept.Body,
				Links: bundle.Outlinks(concept.ID),
			}, nil
		})
	if err != nil {
		return nil, err
	}
	return []tool.AnyTool{search, browse, read}, nil
}
