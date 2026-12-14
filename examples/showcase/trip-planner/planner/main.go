// Command planner plans a trip. It delegates the weather to the weather
// agent, which runs in its own process, over A2A:
//
//	go run ./weather &
//	go run ./planner "Plan 3 days in Tokyo in March."
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/examples/showcase/trip-planner/trip"
)

func main() {
	weather := flag.String("weather", "http://127.0.0.1:9101", "the weather agent's A2A endpoint")
	traces := flag.String("traces", "traces.db", "SQLite file for traces, shared with the weather agent")
	flag.Parse()
	request := strings.Join(flag.Args(), " ")
	if request == "" {
		request = "Plan 3 days in Lisbon in March."
	}
	if err := run(*weather, *traces, request); err != nil {
		log.Fatal(err)
	}
}

func run(weather, traces, request string) error {
	prov, model, err := kit.Model(trip.Scripted)
	if err != nil {
		return err
	}
	tp, err := trip.Tracing("planner", traces)
	if err != nil {
		return err
	}
	defer trip.Shutdown(tp)

	fmt.Println("request:", request)
	answer, history, err := trip.Plan(context.Background(), trip.PlannerConfig{
		Provider:   prov,
		Model:      model,
		WeatherURL: weather,
		Tracer:     tp.Tracer("planner"),
		OnStatus:   func(s string) { fmt.Println("  weather agent:", s) },
	}, request)
	if err != nil {
		return err
	}
	fmt.Println("\ndelegations:")
	for i, h := range history {
		fmt.Printf("  %d. %s: %s\n     -> %s\n", i+1, h.Worker, h.Task, h.Output)
	}
	fmt.Printf("\n%s\n\ntrace saved to %s; browse it with: galdor ui --db %s\n", answer, traces, traces)
	return nil
}
