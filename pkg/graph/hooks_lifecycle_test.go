package graph

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

type hookCtxKey string

// ctxProbe is a node that records whether ctx carries the value under
// key, then increments N.
func ctxProbe(key hookCtxKey, saw *[]string) NodeFunc[counter] {
	return func(ctx context.Context, c counter) (counter, error) {
		if v, ok := ctx.Value(key).(string); ok {
			*saw = append(*saw, v)
		}
		c.N++
		return c, nil
	}
}

func buildProbe(t *testing.T, node NodeFunc[counter]) *Runnable[counter] {
	t.Helper()
	r, err := New[counter]().
		AddNode("probe", node).
		AddEdge(START, "probe").
		AddEdge("probe", END).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestInvokeWith_RunHooksBracketTheRun verifies BeforeRun's context is
// the one nodes run under, and AfterRun observes the run ID, the final
// state and the run error.
func TestInvokeWith_RunHooksBracketTheRun(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	cases := []struct {
		name    string
		nodeErr error
		wantN   int
	}{
		{name: "success", wantN: 1},
		{name: "node error", nodeErr: boom, wantN: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key hookCtxKey = "span"
			var saw []string
			node := ctxProbe(key, &saw)
			if tc.nodeErr != nil {
				node = func(ctx context.Context, c counter) (counter, error) {
					_, _ = ctxProbe(key, &saw)(ctx, c)
					return c, tc.nodeErr
				}
			}
			r := buildProbe(t, node)

			var (
				beforeRunID, afterRunID string
				afterFinal              counter
				afterErr                error
				afterSawValue           bool
			)
			_, err := r.InvokeWith(context.Background(), counter{}, RunOptions[counter]{
				RunID: "run-42",
				Hooks: Hooks[counter]{
					BeforeRun: func(ctx context.Context, runID string, _ counter) context.Context {
						beforeRunID = runID
						return context.WithValue(ctx, key, "from-before-run")
					},
					AfterRun: func(ctx context.Context, runID string, final counter, err error) {
						afterRunID, afterFinal, afterErr = runID, final, err
						_, afterSawValue = ctx.Value(key).(string)
					},
				},
			})
			if !errors.Is(err, tc.nodeErr) {
				t.Fatalf("err = %v, want %v", err, tc.nodeErr)
			}
			if beforeRunID != "run-42" || afterRunID != "run-42" {
				t.Errorf("run IDs seen by hooks = %q/%q, want run-42", beforeRunID, afterRunID)
			}
			if len(saw) != 1 || saw[0] != "from-before-run" {
				t.Errorf("node ctx values = %v, want the BeforeRun context", saw)
			}
			if !afterSawValue {
				t.Error("AfterRun did not receive the BeforeRun context")
			}
			if afterFinal.N != tc.wantN {
				t.Errorf("AfterRun final.N = %d, want %d", afterFinal.N, tc.wantN)
			}
			if !errors.Is(afterErr, tc.nodeErr) {
				t.Errorf("AfterRun err = %v, want %v", afterErr, tc.nodeErr)
			}
		})
	}
}

// TestInvokeWith_BeforeRunNilContextKeepsCallerContext checks that a
// BeforeRun returning nil does not replace the caller's context.
func TestInvokeWith_BeforeRunNilContextKeepsCallerContext(t *testing.T) {
	t.Parallel()
	const key hookCtxKey = "caller"
	var saw []string
	r := buildProbe(t, ctxProbe(key, &saw))
	ctx := context.WithValue(context.Background(), key, "caller-value")
	final, err := r.InvokeWith(ctx, counter{}, RunOptions[counter]{
		Hooks: Hooks[counter]{
			BeforeRun: func(context.Context, string, counter) context.Context { return nil },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if final.N != 1 {
		t.Errorf("final.N = %d, want 1", final.N)
	}
	if len(saw) != 1 || saw[0] != "caller-value" {
		t.Errorf("node ctx values = %v, want the caller's context", saw)
	}
}

func TestMergeHooks_DegenerateInputs(t *testing.T) {
	t.Parallel()
	if !MergeHooks[counter]().IsZero() {
		t.Error("MergeHooks() should be the zero Hooks")
	}
	if !MergeHooks(Hooks[counter]{}, Hooks[counter]{}).IsZero() {
		t.Error("merging only zero hooks should yield the zero Hooks")
	}

	// A single non-zero hook is returned as-is: only its own callbacks
	// are set and they fire.
	var calls int
	only := Hooks[counter]{AfterRun: func(context.Context, string, counter, error) { calls++ }}
	merged := MergeHooks(Hooks[counter]{}, only)
	if merged.BeforeRun != nil || merged.BeforeNode != nil || merged.AfterNode != nil {
		t.Error("merging a single hook must not add callbacks it does not have")
	}
	merged.AfterRun(context.Background(), "r", counter{}, nil)
	if calls != 1 {
		t.Errorf("AfterRun calls = %d, want 1", calls)
	}
}

// TestMergeHooks_ChainsRunAndNodeCallbacks drives a merged hook through a
// real run: BeforeRun contexts chain (the second hook sees the first's
// value), and every After* callback of every hook fires in order.
func TestMergeHooks_ChainsRunAndNodeCallbacks(t *testing.T) {
	t.Parallel()
	const key hookCtxKey = "chain"
	var order []string
	appendCtx := func(ctx context.Context, tag string) context.Context {
		prev, _ := ctx.Value(key).(string)
		return context.WithValue(ctx, key, prev+tag)
	}
	mk := func(tag string) Hooks[counter] {
		return Hooks[counter]{
			BeforeRun: func(ctx context.Context, _ string, _ counter) context.Context {
				order = append(order, "before-run-"+tag)
				return appendCtx(ctx, tag)
			},
			AfterRun: func(_ context.Context, _ string, final counter, _ error) {
				order = append(order, "after-run-"+tag)
				if final.N != 1 {
					t.Errorf("AfterRun %s final.N = %d, want 1", tag, final.N)
				}
			},
			AfterNode: func(_ context.Context, _, node string, step int, _ counter, _ error) {
				order = append(order, "after-node-"+tag)
				if node != "probe" || step != 1 {
					t.Errorf("AfterNode %s got node %q step %d", tag, node, step)
				}
			},
		}
	}
	var saw []string
	r := buildProbe(t, ctxProbe(key, &saw))
	_, err := r.InvokeWith(context.Background(), counter{}, RunOptions[counter]{
		Hooks: MergeHooks(mk("a"), Hooks[counter]{}, mk("b")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(saw) != 1 || saw[0] != "ab" {
		t.Errorf("node ctx value = %v, want [ab] (BeforeRun contexts chained in order)", saw)
	}
	want := []string{"before-run-a", "before-run-b", "after-node-a", "after-node-b", "after-run-a", "after-run-b"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Errorf("callback order = %v, want %v", order, want)
	}
}

// TestRun_PanickingHooksNeverFailTheRun covers every hook kind, with and
// without a Logger: the run completes, and the panic is logged only when
// a Logger is configured.
func TestRun_PanickingHooksNeverFailTheRun(t *testing.T) {
	t.Parallel()
	hooks := map[string]Hooks[counter]{
		"BeforeRun": {BeforeRun: func(context.Context, string, counter) context.Context { panic("hook bug") }},
		"AfterRun":  {AfterRun: func(context.Context, string, counter, error) { panic("hook bug") }},
		"BeforeNode": {BeforeNode: func(context.Context, string, string, int, counter) context.Context {
			panic("hook bug")
		}},
		"AfterNode": {AfterNode: func(context.Context, string, string, int, counter, error) { panic("hook bug") }},
	}
	for name, h := range hooks {
		for _, withLogger := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/no logger", true: "/logger"}[withLogger], func(t *testing.T) {
				t.Parallel()
				var buf bytes.Buffer
				opts := RunOptions[counter]{RunID: "run", Hooks: h}
				if withLogger {
					opts.Logger = slog.New(slog.NewTextHandler(&buf, nil))
				}
				var saw []string
				final, err := buildProbe(t, ctxProbe("unused", &saw)).InvokeWith(context.Background(), counter{}, opts)
				if err != nil {
					t.Fatalf("hook panic failed the run: %v", err)
				}
				if final.N != 1 {
					t.Errorf("final.N = %d, want 1 (node still ran)", final.N)
				}
				logged := buf.String()
				if !withLogger {
					return
				}
				if !strings.Contains(logged, "recovered panic in hook") || !strings.Contains(logged, "hook="+name) {
					t.Errorf("log does not report the %s panic:\n%s", name, logged)
				}
			})
		}
	}
}
