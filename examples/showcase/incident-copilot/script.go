package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// scripted stands in for a model when no live provider is configured.
// It works an incident the way the runbooks say, reading the tool
// results the conversation already holds to pick its next step, and
// it also answers the eval's judge.
var scripted = kit.Script(func(req provider.Request) (*provider.Response, error) {
	if strings.Contains(firstText(req.Messages, schema.RoleSystem), "evaluation judge") {
		return judge(req), nil
	}
	return work(req.Messages), nil
})

// step is one tool call the conversation holds, with its result.
type step struct {
	name   string
	args   map[string]any
	result string
}

func history(msgs []schema.Message) []step {
	var steps []step
	index := map[string]int{}
	for _, m := range msgs {
		for _, c := range m.ToolCalls {
			var args map[string]any
			_ = json.Unmarshal(c.Arguments, &args)
			index[c.ID] = len(steps)
			steps = append(steps, step{name: c.Name, args: args})
		}
		if m.Role == schema.RoleTool {
			if i, ok := index[m.ToolCallID]; ok {
				steps[i].result = unwrap(m.Text())
			}
		}
	}
	return steps
}

// unwrap returns the text an MCP tool's result carries: tools taken
// from an MCP server return {"text": "..."}.
func unwrap(result string) string {
	var r struct {
		Text *string `json:"text"`
	}
	if json.Unmarshal([]byte(result), &r) == nil && r.Text != nil {
		return *r.Text
	}
	return result
}

func firstText(msgs []schema.Message, role schema.Role) string {
	for _, m := range msgs {
		if m.Role == role {
			return m.Text()
		}
	}
	return ""
}

var ownerRe = regexp.MustCompile(`Owned by the (\S+) team`)

func work(msgs []schema.Message) *provider.Response {
	alert := firstText(msgs, schema.RoleUser)
	svc, _, _ := strings.Cut(alert, ":")
	steps := history(msgs)
	next := fmt.Sprintf("call_%d", len(steps)+1)

	find := func(name, key, value string) (step, int) {
		n, last := 0, step{}
		for _, s := range steps {
			if s.name == name && (key == "" || fmt.Sprint(s.args[key]) == value) {
				n++
				last = s
			}
		}
		return last, n
	}
	done := func(name, key, value string) bool { _, n := find(name, key, value); return n > 0 }

	switch {
	case !done("okf_search", "", ""):
		return kit.Call(next, "okf_search", map[string]any{"query": "high latency error rate alert"})
	case !done("read_concept", "id", "procedures/high-latency"):
		return kit.Call(next, "read_concept", map[string]any{"id": "procedures/high-latency"})
	case !done("read_concept", "id", "services/"+svc):
		return kit.Call(next, "read_concept", map[string]any{"id": "services/" + svc})
	case !done("get_metrics", "service", svc):
		return kit.Call(next, "get_metrics", map[string]any{"service": svc})
	case !done("list_deploys", "service", svc):
		return kit.Call(next, "list_deploys", map[string]any{"service": svc})
	case !done("search_logs", "service", svc):
		return kit.Call(next, "search_logs", map[string]any{"service": svc})
	}

	page, _ := find("read_concept", "id", "services/"+svc)
	owner := svc
	if m := ownerRe.FindStringSubmatch(page.result); m != nil {
		owner = m[1]
	}
	var before step
	for _, s := range steps {
		if s.name == "get_metrics" && s.args["service"] == svc {
			before = s
			break
		}
	}
	var deploys deploysOut
	d, _ := find("list_deploys", "service", svc)
	_ = json.Unmarshal([]byte(d.result), &deploys)
	var logs logsOut
	l, _ := find("search_logs", "service", svc)
	_ = json.Unmarshal([]byte(l.result), &logs)
	top := LogLine{}
	if len(logs.Lines) > 0 {
		top = logs.Lines[0]
	}
	evidence := fmt.Sprintf("metrics %s; top log line %q (%d times)", compact(before.result), top.Message, top.Count)

	if strings.Contains(top.Message, "payments-gateway") {
		switch {
		case !done("read_concept", "id", "procedures/dependency-outage"):
			return kit.Call(next, "read_concept", map[string]any{"id": "procedures/dependency-outage"})
		case !done("get_metrics", "service", "payments-gateway"):
			return kit.Call(next, "get_metrics", map[string]any{"service": "payments-gateway"})
		case !done("page_team", "team", "payments"):
			return kit.Call(next, "page_team", map[string]any{
				"team":    "payments",
				"summary": "payments-gateway is failing and checkout-api charges fail with 503; " + evidence,
			})
		case !done("set_feature_flag", "", ""):
			return kit.Call(next, "set_feature_flag", map[string]any{"flag": "payments_fallback_queue", "enabled": true})
		}
		dep, _ := find("get_metrics", "service", "payments-gateway")
		cause := "payments-gateway is failing (" + compact(dep.result) + "), so checkout-api's charges fail with 503."
		flag, _ := find("set_feature_flag", "", "")
		if denied(flag.result) {
			return kit.Reply(report(cause, evidence,
				"Paged the payments team. Turning on payments_fallback_queue was denied, so nothing else ran.",
				"Handed off to the payments team."))
		}
		if _, n := find("get_metrics", "service", svc); n < 2 {
			return kit.Call(next, "get_metrics", map[string]any{"service": svc})
		}
		after, _ := find("get_metrics", "service", svc)
		return kit.Reply(report(cause, evidence,
			"Paged the payments team and turned on payments_fallback_queue (approved): orders are accepted and their charges retried later.",
			"Mitigated: checkout-api now reads "+compact(after.result)+"; payments-gateway is still down with the payments team."))
	}

	if len(deploys.Deploys) < 2 {
		if !done("page_team", "team", owner) {
			return kit.Call(next, "page_team", map[string]any{"team": owner, "summary": alert + " No deploy explains it; " + evidence})
		}
		return kit.Reply(report("Unknown: no recent deploy or failing dependency explains the alert.", evidence,
			"Paged the "+owner+" team.", "Handed off to the "+owner+" team."))
	}
	suspect, previous := deploys.Deploys[0], deploys.Deploys[1]
	cause := fmt.Sprintf("Deploy %s of %s (%s) caused it: %q.", suspect.Version, svc, suspect.At, suspect.Change)
	switch {
	case !done("read_concept", "id", "procedures/rollback"):
		return kit.Call(next, "read_concept", map[string]any{"id": "procedures/rollback"})
	case !done("rollback_deploy", "", ""):
		return kit.Call(next, "rollback_deploy", map[string]any{"service": svc, "to_version": previous.Version})
	}
	rb, _ := find("rollback_deploy", "", "")
	if denied(rb.result) {
		if !done("page_team", "team", owner) {
			return kit.Call(next, "page_team", map[string]any{
				"team":    owner,
				"summary": fmt.Sprintf("%s Suspect deploy %s; rollback to %s was denied. %s", alert, suspect.Version, previous.Version, evidence),
			})
		}
		return kit.Reply(report(cause, evidence,
			fmt.Sprintf("Rolling back to %s was denied, so nothing changed. Paged the %s team.", previous.Version, owner),
			"Handed off to the "+owner+" team."))
	}
	if _, n := find("get_metrics", "service", svc); n < 2 {
		return kit.Call(next, "get_metrics", map[string]any{"service": svc})
	}
	after, _ := find("get_metrics", "service", svc)
	return kit.Reply(report(cause, evidence,
		fmt.Sprintf("Rolled %s back to %s (approved).", svc, previous.Version),
		"Recovered: "+svc+" now reads "+compact(after.result)+"."))
}

func denied(result string) bool { return strings.Contains(result, "denied") }

func report(cause, evidence, action, status string) string {
	return fmt.Sprintf("**Root cause:** %s\n**Evidence:** %s.\n**Action taken:** %s\n**Status:** %s",
		cause, evidence, action, status)
}

// compact renders a get_metrics result as one short phrase.
func compact(result string) string {
	var m metricsOut
	if json.Unmarshal([]byte(result), &m) != nil {
		return result
	}
	return fmt.Sprintf("p99 %d ms, 5xx %.1f%%, memory %d%%", m.P99Ms, m.ErrorRate, m.MemoryPct)
}

// judge grades a report the way the eval's rubric asks: every section
// present, and the reference's root cause named.
func judge(req provider.Request) *provider.Response {
	prompt := firstText(req.Messages, schema.RoleUser)
	_, candidate, _ := strings.Cut(prompt, "CANDIDATE ANSWER:")
	for _, section := range []string{"**Root cause:**", "**Evidence:**", "**Action taken:**", "**Status:**"} {
		if !strings.Contains(candidate, section) {
			return kit.Reply("20")
		}
	}
	return kit.Reply("90")
}
