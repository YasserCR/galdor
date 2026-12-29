package graph

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// collect drains ch, failing the test if it does not close within a
// generous guard (the guard is a hang detector, not a correctness
// condition).
func collect[S any](t *testing.T, ch <-chan Event[S]) []Event[S] {
	t.Helper()
	guard := time.After(10 * time.Second)
	var events []Event[S]
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return events
			}
			events = append(events, ev)
		case <-guard:
			t.Fatal("stream did not close")
			return nil
		}
	}
}

func lastEvent[S any](t *testing.T, events []Event[S]) Event[S] {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("no events")
	}
	return events[len(events)-1]
}

func TestStreamWith_CheckpointerWithoutRunIDRejected(t *testing.T) {
	t.Parallel()
	r := buildCounter(t)
	events := collect(t, r.StreamWith(context.Background(), counter{Limit: 1}, RunOptions[counter]{
		Checkpointer: NewMemoryCheckpointer[counter](),
	}))
	if len(events) != 1 {
		t.Fatalf("events = %+v, want a single error event before any run_start", events)
	}
	if events[0].Type != EventError || !errors.Is(events[0].Err, ErrCheckpointerMissingRunID) {
		t.Errorf("event = %+v, want ErrCheckpointerMissingRunID", events[0])
	}
}

// TestStreamWith_RunTimeoutEndsStream verifies the run-level deadline
// reaches the node and ends the stream with an EventError carrying
// DeadlineExceeded, never a run_end, and that AfterRun gets the same
// error. The run repeats because a lost terminal event shows up only on
// some runs.
func TestStreamWith_RunTimeoutEndsStream(t *testing.T) {
	t.Parallel()
	nodeErr := make(chan error, 1)
	r, err := New[counter]().
		AddNode("wait", func(ctx context.Context, c counter) (counter, error) {
			<-ctx.Done()
			select {
			case nodeErr <- ctx.Err():
			default:
			}
			return c, ctx.Err()
		}).
		AddEdge(START, "wait").
		AddEdge("wait", END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		afterErr := make(chan error, 1)
		events := collect(t, r.StreamWith(context.Background(), counter{}, RunOptions[counter]{
			Timeout: 2 * time.Millisecond,
			Hooks: Hooks[counter]{AfterRun: func(_ context.Context, _ string, _ counter, err error) {
				afterErr <- err
			}},
		}))
		if i == 0 {
			if got := <-nodeErr; !errors.Is(got, context.DeadlineExceeded) {
				t.Fatalf("node observed %v, want DeadlineExceeded from the run timeout", got)
			}
		}
		last := lastEvent(t, events)
		if last.Type != EventError || !errors.Is(last.Err, context.DeadlineExceeded) {
			t.Fatalf("run %d: last event = %+v, want an EventError with DeadlineExceeded", i, last)
		}
		for _, ev := range events {
			if ev.Type == EventRunEnd {
				t.Errorf("run %d: timed-out stream emitted run_end: %+v", i, ev)
			}
		}
		if got := <-afterErr; !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("run %d: AfterRun err = %v, want DeadlineExceeded", i, got)
		}
	}
}

// TestStreamWith_NodeTimeoutBoundsEachNode verifies that NodeTimeout
// gives every node its own deadline: a quick node completes, a node that
// blocks on ctx is aborted with DeadlineExceeded.
func TestStreamWith_NodeTimeoutBoundsEachNode(t *testing.T) {
	t.Parallel()
	var quickHadDeadline atomic.Bool
	r, err := New[counter]().
		AddNode("quick", func(ctx context.Context, c counter) (counter, error) {
			_, ok := ctx.Deadline()
			quickHadDeadline.Store(ok)
			c.N = 1
			return c, nil
		}).
		AddNode("slow", func(ctx context.Context, c counter) (counter, error) {
			<-ctx.Done()
			return c, ctx.Err()
		}).
		AddEdge(START, "quick").
		AddEdge("quick", "slow").
		AddEdge("slow", END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	events := collect(t, r.StreamWith(context.Background(), counter{}, RunOptions[counter]{
		NodeTimeout: 100 * time.Millisecond,
	}))
	if !quickHadDeadline.Load() {
		t.Error("node context carried no deadline despite NodeTimeout")
	}
	last := lastEvent(t, events)
	if last.Type != EventError || last.Node != "slow" || !errors.Is(last.Err, context.DeadlineExceeded) {
		t.Fatalf("last event = %+v, want DeadlineExceeded from slow", last)
	}
	var quickEnded bool
	for _, ev := range events {
		if ev.Type == EventNodeEnd && ev.Node == "quick" && ev.State.N == 1 {
			quickEnded = true
		}
	}
	if !quickEnded {
		t.Error("quick node did not complete under the per-node budget")
	}
}

func TestStreamWith_MaxStepsOverride(t *testing.T) {
	t.Parallel()
	r := buildCounter(t)
	events := collect(t, r.StreamWith(context.Background(), counter{Limit: 100}, RunOptions[counter]{
		MaxSteps: 2,
	}))
	last := lastEvent(t, events)
	if last.Type != EventError || !errors.Is(last.Err, ErrMaxSteps) {
		t.Fatalf("last event = %+v, want ErrMaxSteps", last)
	}
	if !strings.Contains(last.Err.Error(), "limit 2") {
		t.Errorf("err = %q, want the per-call limit 2", last.Err)
	}
	if last.Step != 2 {
		t.Errorf("error step = %d, want 2", last.Step)
	}
}

func TestStream_RouterErrorEndsStream(t *testing.T) {
	t.Parallel()
	r, err := New[counter]().
		AddNode("x", noop).
		AddEdge(START, "x").
		AddConditionalEdge("x", func(_ counter) string { return "" }).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	events := collect(t, r.Stream(context.Background(), counter{}))
	last := lastEvent(t, events)
	if last.Type != EventError || !errors.Is(last.Err, ErrEmptyRouterResult) {
		t.Fatalf("last event = %+v, want ErrEmptyRouterResult", last)
	}
	if last.Node != "x" || last.Step != 1 {
		t.Errorf("error event at node %q step %d, want x step 1", last.Node, last.Step)
	}
	for _, ev := range events {
		if ev.Type == EventEdgeTraversed {
			t.Errorf("edge traversed despite the router error: %+v", ev)
		}
	}
}

// panickingCheckpointer panics on Save: user code that runs on the
// streaming goroutine outside the node guard.
type panickingCheckpointer struct{ *MemoryCheckpointer[counter] }

func (panickingCheckpointer) Save(context.Context, Checkpoint[counter]) error {
	panic("checkpointer bug")
}

// TestStreamWith_CheckpointerPanicBecomesErrorEvent verifies the stream
// goroutine's backstop: a panic outside node bodies terminates the
// stream with an EventError carrying a *PanicError instead of crashing.
func TestStreamWith_CheckpointerPanicBecomesErrorEvent(t *testing.T) {
	t.Parallel()
	r := buildCounter(t)
	afterErr := make(chan error, 1)
	events := collect(t, r.StreamWith(context.Background(), counter{N: 3, Limit: 5}, RunOptions[counter]{
		Checkpointer: panickingCheckpointer{NewMemoryCheckpointer[counter]()},
		RunID:        "run",
		Hooks: Hooks[counter]{AfterRun: func(_ context.Context, _ string, _ counter, err error) {
			afterErr <- err
		}},
	}))
	if got := <-afterErr; !errors.Is(got, ErrPanic) {
		t.Errorf("AfterRun err = %v, want the recovered panic", got)
	}
	last := lastEvent(t, events)
	if last.Type != EventError || !errors.Is(last.Err, ErrPanic) {
		t.Fatalf("last event = %+v, want a recovered panic", last)
	}
	var pe *PanicError
	if !errors.As(last.Err, &pe) || pe.Value != "checkpointer bug" {
		t.Fatalf("err = %#v, want *PanicError with the panic value", last.Err)
	}
	if len(pe.Stack) == 0 {
		t.Error("PanicError.Stack is empty")
	}
	if last.State.N != 3 {
		t.Errorf("error event state N = %d, want the last observed state (3)", last.State.N)
	}
}

// The stalled-consumer tests below pin down what happens when the
// consumer stops reading and cancels the context. The event buffer
// holds 16 events; with r events read by the test the producer can emit
// 16+r events before an emit has to wait. The run below emits one
// run_start and then node_start, node_end, edge_traversed per step, so
// the cancel point is chosen to fall exactly on the first emit that
// finds the buffer full: that emit must observe the cancellation and
// stop the producer without running anything further.

// loopForever compiles a self-looping graph whose node and router can
// be instrumented.
func loopForever(t *testing.T, node NodeFunc[counter], router Router[counter]) *Runnable[counter] {
	t.Helper()
	r, err := New[counter]().
		AddNode("inc", node).
		AddEdge(START, "inc").
		AddConditionalEdge("inc", router).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// cancelOnSave cancels the run when the per-step checkpoint for step
// cancelAt is saved, i.e. right before that step's node_start emit.
type cancelOnSave struct {
	*MemoryCheckpointer[counter]
	cancelAt int
	cancel   context.CancelFunc
}

func (c cancelOnSave) Save(ctx context.Context, ck Checkpoint[counter]) error {
	if ck.Reason == CheckpointReasonStep && ck.Step == c.cancelAt {
		c.cancel()
	}
	return c.MemoryCheckpointer.Save(ctx, ck)
}

func TestStream_StalledConsumerCancel(t *testing.T) {
	t.Parallel()
	const cancelStep = 6
	inc := func(runs *atomic.Int32) NodeFunc[counter] {
		return func(_ context.Context, c counter) (counter, error) {
			runs.Add(1)
			c.N++
			return c, nil
		}
	}
	loop := func(counter) string { return "inc" }

	cases := []struct {
		name string
		// reads is how many events the test consumes before stalling.
		reads int
		// setup wires the cancellation point.
		setup func(cancel context.CancelFunc, runs *atomic.Int32) (*Runnable[counter], RunOptions[counter])
		// wantRuns is how many node executions happened.
		wantRuns int32
		// wantLast is the type of the final event delivered.
		wantLast EventType
	}{
		{
			name:  "cancel before node_start",
			reads: 0,
			setup: func(cancel context.CancelFunc, runs *atomic.Int32) (*Runnable[counter], RunOptions[counter]) {
				cp := cancelOnSave{MemoryCheckpointer: NewMemoryCheckpointer[counter](), cancelAt: cancelStep, cancel: cancel}
				return loopForever(t, inc(runs), loop), RunOptions[counter]{Checkpointer: cp, RunID: "run"}
			},
			wantRuns: cancelStep - 1,
			wantLast: EventEdgeTraversed,
		},
		{
			name:  "cancel inside node",
			reads: 1,
			setup: func(cancel context.CancelFunc, runs *atomic.Int32) (*Runnable[counter], RunOptions[counter]) {
				node := func(ctx context.Context, c counter) (counter, error) {
					c, err := inc(runs)(ctx, c)
					if c.N == cancelStep {
						cancel()
					}
					return c, err
				}
				return loopForever(t, node, loop), RunOptions[counter]{}
			},
			wantRuns: cancelStep,
			wantLast: EventNodeStart,
		},
		{
			name:  "cancel inside router",
			reads: 2,
			setup: func(cancel context.CancelFunc, runs *atomic.Int32) (*Runnable[counter], RunOptions[counter]) {
				router := func(c counter) string {
					if c.N == cancelStep {
						cancel()
					}
					return "inc"
				}
				return loopForever(t, inc(runs), router), RunOptions[counter]{}
			},
			wantRuns: cancelStep,
			wantLast: EventNodeEnd,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var runs atomic.Int32
			r, opts := tc.setup(cancel, &runs)
			opts.MaxSteps = 1000
			done := make(chan struct{})
			var afterErr error
			opts.Hooks.AfterRun = func(_ context.Context, _ string, _ counter, err error) {
				afterErr = err
				close(done)
			}

			ch := r.StreamWith(ctx, counter{}, opts)
			var events []Event[counter]
			for i := 0; i < tc.reads; i++ {
				events = append(events, <-ch)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("producer did not stop after the cancellation")
			}
			events = append(events, collect(t, ch)...)

			if want := 16 + tc.reads; len(events) != want {
				t.Fatalf("delivered %d events, want %d", len(events), want)
			}
			if got := lastEvent(t, events).Type; got != tc.wantLast {
				t.Errorf("last event = %s, want %s", got, tc.wantLast)
			}
			for _, ev := range events {
				if ev.Type == EventError || ev.Type == EventRunEnd {
					t.Errorf("unexpected terminal event %+v after the consumer cancelled", ev)
				}
			}
			if got := runs.Load(); got != tc.wantRuns {
				t.Errorf("node runs = %d, want %d", got, tc.wantRuns)
			}
			// The run did not finish: AfterRun must not see a success.
			if !errors.Is(afterErr, context.Canceled) {
				t.Errorf("AfterRun err = %v, want context.Canceled", afterErr)
			}
		})
	}
}
