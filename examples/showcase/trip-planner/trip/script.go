package trip

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Scripted stands in for a model when no live provider is configured.
// It plays the three roles, telling them apart by their system prompt:
// the supervisor, the budget agent and the weather agent.
var Scripted = kit.Script(func(req provider.Request) (*provider.Response, error) {
	var system, user, result string
	for _, m := range req.Messages {
		switch m.Role {
		case schema.RoleSystem:
			system += m.Text()
		case schema.RoleUser:
			user = m.Text()
		case schema.RoleTool:
			result = m.Text()
		}
	}
	switch {
	case strings.Contains(system, "routing supervisor"):
		return route(user), nil
	case strings.Contains(system, "budget agent"):
		return budgetTurn(user, result), nil
	case strings.Contains(system, "weather agent"):
		return weatherTurn(user, result), nil
	}
	return nil, fmt.Errorf("scripted model: unknown role")
})

var daysRe = regexp.MustCompile(`(\d+)[ -]days?`)

func tripOf(text string) (city, month string, days int) {
	city, month, days = mentioned(text, Cities), mentioned(text, Months), 3
	if m := daysRe.FindStringSubmatch(text); m != nil {
		_, _ = fmt.Sscan(m[1], &days)
	}
	return city, month, days
}

// route plays the supervisor: weather first, then budget, then finish.
func route(payload string) *provider.Response {
	_, rest, _ := strings.Cut(payload, "User request:\n")
	request, work, _ := strings.Cut(rest, "\n\nWork completed so far:\n")
	city, month, days := tripOf(request)
	if city == "" || month == "" {
		return decision(map[string]string{"final": "Tell me the city and the month of your trip. I know " +
			strings.Join(Cities, ", ") + " in " + strings.Join(Months, ", ") + "."})
	}
	outputs := map[string]string{}
	for _, line := range strings.Split(work, "\n") {
		for _, w := range []string{"weather", "budget"} {
			if strings.Contains(line, "["+w+"]") {
				if _, out, ok := strings.Cut(line, "-> "); ok {
					outputs[w] = out
				}
			}
		}
	}
	switch {
	case outputs["weather"] == "":
		return decision(map[string]string{"worker": "weather", "task": fmt.Sprintf("What is the weather usually like in %s in %s?", city, month)})
	case outputs["budget"] == "":
		return decision(map[string]string{"worker": "budget", "task": fmt.Sprintf("Estimate the cost of %d days in %s.", days, city)})
	}
	return decision(map[string]string{"final": fmt.Sprintf("%d days in %s in %s. Weather: %s Budget: %s",
		days, city, month, outputs["weather"], outputs["budget"])})
}

func decision(v map[string]string) *provider.Response {
	raw, _ := json.Marshal(v)
	return kit.Reply(string(raw))
}

func budgetTurn(task, result string) *provider.Response {
	city, _, days := tripOf(task)
	if result == "" {
		return kit.Call("call_cost", "daily_costs", map[string]string{"city": city})
	}
	var c dailyCost
	if err := json.Unmarshal([]byte(result), &c); err != nil {
		return kit.Reply("I could not get cost data: " + result)
	}
	return kit.Reply(fmt.Sprintf("A mid-range day in %s costs about $%d ($%d lodging, $%d food, $%d transport). %d days come to about $%d.",
		c.City, c.Total, c.Lodging, c.Food, c.Transport, days, c.Total*days))
}

func weatherTurn(question, result string) *provider.Response {
	city, month, _ := tripOf(question)
	if result == "" {
		return kit.Call("call_weather", "typical_weather", map[string]string{"city": city, "month": month})
	}
	var c climate
	if err := json.Unmarshal([]byte(result), &c); err != nil {
		return kit.Reply("I could not get weather data: " + result)
	}
	pack := "layers and a light jacket"
	switch {
	case c.HighC >= 25:
		pack = "light clothes and sunscreen"
	case c.HighC <= 5:
		pack = "a warm coat, gloves and boots"
	}
	if c.RainDays >= 8 && c.HighC > 5 {
		pack += ", plus a rain jacket"
	}
	return kit.Reply(fmt.Sprintf("%s in %s is usually %s: highs around %d°C, lows around %d°C, %d rainy days. Pack %s.",
		c.City, c.Month, c.Summary, c.HighC, c.LowC, c.RainDays, pack))
}
