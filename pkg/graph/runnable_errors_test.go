package graph

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
)

var errSave = errors.New("checkpoint store unavailable")

// failingCheckpointer delegates to a MemoryCheckpointer but fails every
// Save whose Reason equals failOn.
type failingCheckpointer struct {
	*MemoryCheckpointer[counter]
	failOn CheckpointReason
}

func (f failingCheckpointer) Save(ctx context.Context, ck Checkpoint[counter]) error {
	if ck.Reason == f.failOn {
		return errSave
	}
	return f.MemoryCheckpointer.Save(ctx, ck)
}

// loadErrorCheckpointer fails every Load.
type loadErrorCheckpointer struct {
	*MemoryCheckpointer[counter]
	err error
}

func (l loadErrorCheckpointer) Load(context.Context, string) (Checkpoint[counter], bool, error) {
	return Checkpoint[counter]{}, false, l.err
}

// buildIncOnce compiles START -> inc -> END, optionally gating inc
// behind an interrupt. runs counts node executions.
func buildIncOnce(t *testing.T, gated bool, runs *atomic.Int32) *Runnable[counter] {
	t.Helper()
	g := New[counter]().
		AddNode("inc", func(_ context.Context, c counter) (counter, error) {
			runs.Add(1)
			c.N++
			return c, nil
		}).
		AddEdge(START, "inc").
		AddEdge("inc", END)
	if gated {
		g = g.InterruptBefore("inc")
	}
	r, err := g.Compile()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

var checkpointFailureCases = []struct {
	name      string
	failOn    CheckpointReason
	gated     bool
	wantRuns  int32
	wantFinal int
}{
	// The per-step save precedes the node, so the node never runs.
	{name: "step save", failOn: CheckpointReasonStep, wantRuns: 0, wantFinal: 0},
	// The interrupt save fails instead of pausing; nothing runs.
	{name: "interrupt save", failOn: CheckpointReasonInterrupt, gated: true, wantRuns: 0, wantFinal: 0},
	// The terminal save happens after the node; its output is kept.
	{name: "end save", failOn: CheckpointReasonEnd, wantRuns: 1, wantFinal: 1},
}

// TestInvokeWith_CheckpointSaveFailureAbortsRun verifies that a failing
// Checkpointer.Save stops the run with a wrapped error at every save
// point, rather than continuing without durability.
func TestInvokeWith_CheckpointSaveFailureAbortsRun(t *testing.T) {
	t.Parallel()
	for _, tc := range checkpointFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var runs atomic.Int32
			r := buildIncOnce(t, tc.gated, &runs)
			cp := failingCheckpointer{MemoryCheckpointer: NewMemoryCheckpointer[counter](), failOn: tc.failOn}
			final, err := r.InvokeWith(context.Background(), counter{}, RunOptions[counter]{
				Checkpointer: cp, RunID: "run",
			})
			if !errors.Is(err, errSave) {
				t.Fatalf("err = %v, want errSave", err)
			}
			if !strings.Contains(err.Error(), "graph: save checkpoint") {
				t.Errorf("err = %q, want it prefixed with the save-checkpoint context", err)
			}
			if errors.Is(err, ErrInterrupted) {
				t.Errorf("a failed interrupt save must not be reported as ErrInterrupted: %v", err)
			}
			if got := runs.Load(); got != tc.wantRuns {
				t.Errorf("node runs = %d, want %d", got, tc.wantRuns)
			}
			if final.N != tc.wantFinal {
				t.Errorf("final.N = %d, want %d", final.N, tc.wantFinal)
			}
		})
	}
}

// TestStreamWith_CheckpointSaveFailureEndsStream is the streaming
// counterpart: the stream ends with an EventError wrapping the save
// error and never emits EventRunEnd.
func TestStreamWith_CheckpointSaveFailureEndsStream(t *testing.T) {
	t.Parallel()
	for _, tc := range checkpointFailureCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var runs atomic.Int32
			r := buildIncOnce(t, tc.gated, &runs)
			cp := failingCheckpointer{MemoryCheckpointer: NewMemoryCheckpointer[counter](), failOn: tc.failOn}
			var events []Event[counter]
			for ev := range r.StreamWith(context.Background(), counter{}, RunOptions[counter]{
				Checkpointer: cp, RunID: "run",
			}) {
				events = append(events, ev)
			}
			last := events[len(events)-1]
			if last.Type != EventError || !errors.Is(last.Err, errSave) {
				t.Fatalf("last event = %+v, want EventError wrapping errSave", last)
			}
			for _, ev := range events {
				if ev.Type == EventRunEnd {
					t.Errorf("stream emitted EventRunEnd despite the save failure")
				}
			}
			if got := runs.Load(); got != tc.wantRuns {
				t.Errorf("node runs = %d, want %d", got, tc.wantRuns)
			}
		})
	}
}

func TestResume_LoadErrorIsWrapped(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	r := buildIncOnce(t, false, &runs)
	storeDown := errors.New("store down")
	_, err := r.Resume(context.Background(), RunOptions[counter]{
		Checkpointer: loadErrorCheckpointer{MemoryCheckpointer: NewMemoryCheckpointer[counter](), err: storeDown},
		RunID:        "run",
	})
	if !errors.Is(err, storeDown) {
		t.Fatalf("err = %v, want the Load error", err)
	}
	if !strings.Contains(err.Error(), "graph: load checkpoint") {
		t.Errorf("err = %q, want the load-checkpoint context", err)
	}
	if runs.Load() != 0 {
		t.Error("no node may run when the checkpoint cannot be loaded")
	}
}

// TestResume_CheckpointForRemovedNode covers resuming a checkpoint whose
// Node is no longer part of the graph (e.g. the topology changed between
// the save and the resume).
func TestResume_CheckpointForRemovedNode(t *testing.T) {
	t.Parallel()
	var runs atomic.Int32
	r := buildIncOnce(t, false, &runs)
	cp := NewMemoryCheckpointer[counter]()
	if err := cp.Save(context.Background(), Checkpoint[counter]{
		RunID: "run", Step: 2, Node: "removed", State: counter{N: 4}, Reason: CheckpointReasonInterrupt,
	}); err != nil {
		t.Fatal(err)
	}
	final, err := r.Resume(context.Background(), RunOptions[counter]{Checkpointer: cp, RunID: "run"})
	if !errors.Is(err, ErrUnknownNode) {
		t.Fatalf("err = %v, want ErrUnknownNode", err)
	}
	if !strings.Contains(err.Error(), `"removed"`) {
		t.Errorf("err = %q, want it to name the missing node", err)
	}
	if final.N != 4 {
		t.Errorf("final.N = %d, want the checkpointed state (4)", final.N)
	}
	if runs.Load() != 0 {
		t.Error("no node may run")
	}
}

// TestRunnable_NotFromCompileFailsCleanly verifies that a Runnable that
// was not produced by Compile reports sentinel errors instead of
// panicking.
func TestRunnable_NotFromCompileFailsCleanly(t *testing.T) {
	t.Parallel()

	t.Run("zero value Invoke", func(t *testing.T) {
		t.Parallel()
		var r Runnable[counter]
		if _, err := r.Invoke(context.Background(), counter{}); !errors.Is(err, ErrUnknownNode) {
			t.Fatalf("err = %v, want ErrUnknownNode", err)
		}
	})

	t.Run("zero value Stream", func(t *testing.T) {
		t.Parallel()
		var r Runnable[counter]
		var events []Event[counter]
		for ev := range r.Stream(context.Background(), counter{}) {
			events = append(events, ev)
		}
		if len(events) != 2 || events[0].Type != EventRunStart {
			t.Fatalf("events = %+v, want [run_start error]", events)
		}
		if events[1].Type != EventError || !errors.Is(events[1].Err, ErrUnknownNode) || events[1].Step != 1 {
			t.Errorf("error event = %+v, want ErrUnknownNode at step 1", events[1])
		}
	})

	t.Run("node without outgoing edge", func(t *testing.T) {
		t.Parallel()
		r := &Runnable[counter]{
			nodes: map[string]NodeFunc[counter]{"x": func(_ context.Context, c counter) (counter, error) {
				c.N = 7
				return c, nil
			}},
			entry: "x",
		}
		final, err := r.Invoke(context.Background(), counter{})
		if !errors.Is(err, ErrNoOutgoingEdge) {
			t.Fatalf("err = %v, want ErrNoOutgoingEdge", err)
		}
		if final.N != 7 {
			t.Errorf("final.N = %d, want the node's output (7)", final.N)
		}
	})
}

// TestInvoke_CallerCancelBetweenStepsReturnedVerbatim checks that a
// caller-cancelled context observed between steps stops the run before
// the next node and is returned as-is (no run-timeout wrapping).
func TestInvoke_CallerCancelBetweenStepsReturnedVerbatim(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var secondRan atomic.Bool
	r, err := New[counter]().
		AddNode("first", func(_ context.Context, c counter) (counter, error) {
			c.N = 1
			cancel()
			return c, nil
		}).
		AddNode("second", func(_ context.Context, c counter) (counter, error) {
			secondRan.Store(true)
			return c, nil
		}).
		AddEdge(START, "first").
		AddEdge("first", "second").
		AddEdge("second", END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	final, err := r.Invoke(ctx, counter{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if err.Error() != context.Canceled.Error() {
		t.Errorf("err = %q, want the bare context error", err)
	}
	if secondRan.Load() {
		t.Error("second node ran after the context was cancelled")
	}
	if final.N != 1 {
		t.Errorf("final.N = %d, want first's output (1)", final.N)
	}
}

// TestInvokeWith_PlainNodeErrorIsNotLoggedAsPanic checks that the
// Logger only receives panic reports, not ordinary node errors.
func TestInvokeWith_PlainNodeErrorIsNotLoggedAsPanic(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	r, err := New[counter]().
		AddNode("fail", func(_ context.Context, c counter) (counter, error) { return c, boom }).
		AddEdge(START, "fail").
		AddEdge("fail", END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_, err = r.InvokeWith(context.Background(), counter{}, RunOptions[counter]{
		Logger: slog.New(slog.NewTextHandler(&buf, nil)),
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if errors.Is(err, ErrPanic) {
		t.Errorf("plain error must not match ErrPanic: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("logger received output for a plain node error:\n%s", buf.String())
	}
}

func TestPanicError_UnwrapOnlyForErrorValues(t *testing.T) {
	t.Parallel()
	inner := errors.New("inner")
	cases := []struct {
		name      string
		value     any
		wantInner error
	}{
		{name: "string value", value: "boom", wantInner: nil},
		{name: "int value", value: 42, wantInner: nil},
		{name: "error value", value: inner, wantInner: inner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pe := &PanicError{Value: tc.value}
			if got := pe.Unwrap(); !errors.Is(got, tc.wantInner) {
				t.Errorf("Unwrap() = %v, want %v", got, tc.wantInner)
			}
			if !errors.Is(pe, ErrPanic) {
				t.Error("every PanicError must match ErrPanic")
			}
		})
	}
}
