package eval_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/eval"
)

// runAndExitModeEnv selects the configuration the child process runs
// RunAndExit with. RunAndExit ends the process, so it is exercised in a
// re-executed copy of this test binary.
const runAndExitModeEnv = "GALDOR_EVAL_RUNANDEXIT_MODE"

func runAndExitConfig(mode string) eval.Config {
	cfg := eval.Config{
		Dataset: eval.Dataset{Name: "gate", Version: "1", Cases: []eval.Case{
			{ID: "a", Input: "a", Expected: "a"},
			{ID: "b", Input: "b", Expected: "b"},
		}},
		// Answers "a" to everything: case a passes, case b fails.
		Subject: func(context.Context, string) (string, error) { return "a", nil },
		Scorers: []eval.Scorer{eval.ExactMatch{}},
	}
	switch mode {
	case "half-meets":
		cfg.MinPass = eval.Threshold(0.5)
	case "default-threshold":
	case "bad-threshold":
		cfg.MinPass = eval.Threshold(1.5)
	case "setup-error":
		cfg.Scorers = nil
	}
	return cfg
}

func TestRunAndExit_Child(t *testing.T) {
	mode := os.Getenv(runAndExitModeEnv)
	if mode == "" {
		t.Skip("only runs in the child process of TestRunAndExit")
	}
	eval.RunAndExit(context.Background(), runAndExitConfig(mode))
}

func TestRunAndExit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		mode       string
		wantCode   int
		wantStderr string
	}{
		{"half-meets", 0, "Pass rate: 50.0%"},
		{"default-threshold", 1, "eval: pass rate 50.0% < threshold 100.0%"},
		{"bad-threshold", 2, "MinPass 1.50 out of range [0,1]"},
		{"setup-error", 2, "eval: setup error: eval: Config.Scorers must be non-empty"},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestRunAndExit_Child$") // #nosec G204 -- re-executes this test binary
			cmd.Env = append(os.Environ(), runAndExitModeEnv+"="+tc.mode)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			err := cmd.Run()
			code := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				code = exitErr.ExitCode()
			} else if err != nil {
				t.Fatalf("run child: %v", err)
			}
			if code != tc.wantCode {
				t.Errorf("exit code = %d, want %d; stderr:\n%s", code, tc.wantCode, stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr missing %q:\n%s", tc.wantStderr, stderr.String())
			}
		})
	}
}
