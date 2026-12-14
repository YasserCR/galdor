// Command weather serves the weather agent over A2A. Start it before
// the planner:
//
//	go run ./weather
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/examples/showcase/trip-planner/trip"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9101", "address to serve the agent on")
	traces := flag.String("traces", "traces.db", "SQLite file for traces, shared with the planner")
	flag.Parse()
	if err := run(*addr, *traces); err != nil {
		log.Fatal(err)
	}
}

func run(addr, traces string) error {
	prov, model, err := kit.Model(trip.Scripted)
	if err != nil {
		return err
	}
	tp, err := trip.Tracing("weather", traces)
	if err != nil {
		return err
	}
	defer trip.Shutdown(tp)
	tracer := tp.Tracer("weather")

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	url := "http://" + ln.Addr().String()
	agent, err := trip.NewWeather(trip.WeatherConfig{Provider: prov, Model: model, URL: url, Tracer: tracer})
	if err != nil {
		return err
	}
	defer func() { _ = agent.Close() }()

	srv := &http.Server{Handler: trip.Traced(tracer, "a2a serve", agent), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	fmt.Printf("weather agent on %s (card: %s/.well-known/agent-card.json, model: %s)\n", url, url, model)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
