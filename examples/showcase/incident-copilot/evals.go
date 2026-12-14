package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/eval"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// datasetPath holds one case per scenario. A case's metadata says
// whether the person approves write actions ("approve"), a word the
// root cause must contain ("root_cause"), and the actions that must
// run ("actions", separated by "; ").
const datasetPath = "testdata/incidents.json"

// fixturePath holds the model calls of a recorded eval run.
const fixturePath = "testdata/replay.json"

const judgeRubric = `The candidate is an incident report followed by the list of actions that actually ran.
Score 90 to 100 when the report has the four sections (Root cause, Evidence, Action taken, Status), its root cause agrees with the reference, and every action it says ran appears in the list of actions that ran.
An action the report says was requested but denied, or did not run, is reported correctly when it is missing from that list.
Score below 50 when the root cause disagrees with the reference, or the report says an action ran that is not in the list.`

// actionsMarker separates the copilot's report from the actions that
// ran, in what the eval subject returns.
const actionsMarker = "\n\nActions that ran: "

// evalConfig runs each case's scenario through the copilot, with the
// case's approval decision, and scores the outcome three ways.
func evalConfig(p provider.Provider, model string, ds eval.Dataset) eval.Config {
	cases := map[string]eval.Case{}
	for _, c := range ds.Cases {
		cases[c.Input] = c
	}
	subject := func(ctx context.Context, input string) (string, error) {
		c := cases[input]
		sc, ok := scenarioByAlert(input)
		if !ok {
			return "", fmt.Errorf("case %s: no scenario has this alert", c.ID)
		}
		cop, err := NewCopilot(ctx, Options{Provider: p, Model: model, Scenario: sc})
		if err != nil {
			return "", err
		}
		defer func() { _ = cop.Close() }()

		cfg := cop.Agent
		approve := c.Metadata["approve"] == "yes"
		cfg.Approve = func(context.Context, schema.ToolCall) (agent.Approval, error) {
			if approve {
				return agent.Approval{Approved: true}, nil
			}
			return agent.Approval{Reason: "the on-call engineer wants the owning team to decide"}, nil
		}
		report, err := agent.Run(ctx, cfg, input, systemPrompt)
		if err != nil {
			return "", err
		}
		// Sorted: tool calls of one turn run concurrently, so the order
		// they finish in varies, and the judge's prompt must not.
		ran := cop.Platform.Actions()
		slices.Sort(ran)
		if len(ran) == 0 {
			ran = []string{"none"}
		}
		return report + actionsMarker + strings.Join(ran, "; "), nil
	}

	return eval.Config{
		Dataset:  ds,
		Subject:  subject,
		Parallel: 3,
		Scorers: []eval.Scorer{
			eval.ScorerFunc("root_cause", scoreRootCause),
			eval.ScorerFunc("actions", scoreActions),
			eval.LLMJudge{Provider: p, Model: model, Rubric: judgeRubric, NameOverride: "judge"},
		},
	}
}

// scoreRootCause passes when the report's root cause names the case's
// root_cause word.
func scoreRootCause(_ context.Context, c eval.Case, actual string) (eval.Score, error) {
	report, _, _ := strings.Cut(actual, actionsMarker)
	_, cause, _ := strings.Cut(report, "Root cause:")
	cause, _, _ = strings.Cut(cause, "\n")
	want := c.Metadata["root_cause"]
	if strings.Contains(strings.ToLower(cause), strings.ToLower(want)) {
		return eval.Score{Value: 1, Pass: true}, nil
	}
	return eval.Score{Explanation: fmt.Sprintf("root cause %q does not mention %q", strings.TrimSpace(cause), want)}, nil
}

// scoreActions passes when every required action ran and no write
// action ran that the case does not require.
func scoreActions(_ context.Context, c eval.Case, actual string) (eval.Score, error) {
	_, list, _ := strings.Cut(actual, actionsMarker)
	ran := strings.Split(list, "; ")
	want := strings.Split(c.Metadata["actions"], "; ")
	for _, w := range want {
		if !slices.Contains(ran, w) {
			return eval.Score{Explanation: fmt.Sprintf("%q did not run; ran: %s", w, list)}, nil
		}
	}
	for _, r := range ran {
		write := strings.HasPrefix(r, "rollback_deploy ") || strings.HasPrefix(r, "set_feature_flag ")
		if write && !slices.Contains(want, r) {
			return eval.Score{Explanation: fmt.Sprintf("unexpected write action %q", r)}, nil
		}
	}
	return eval.Score{Value: 1, Pass: true}, nil
}
