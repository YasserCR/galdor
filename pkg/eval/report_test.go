package eval_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/eval"
)

func fixedScorer(name string, pass bool, value float64) eval.Scorer {
	return eval.ScorerFunc(name, func(context.Context, eval.Case, string) (eval.Score, error) {
		return eval.Score{Value: value, Pass: pass}, nil
	})
}

func TestPrintSummary_ErroredAndFailingCases(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 120)
	report, err := eval.Run(context.Background(), eval.Config{
		Dataset: eval.Dataset{Name: "ds", Version: "1", Cases: []eval.Case{
			{ID: "boom", Input: "err"},
			{ID: "weak", Input: "fail"},
		}},
		Subject: func(_ context.Context, in string) (string, error) {
			if in == "err" {
				return "", errors.New("subject failed:\n" + long)
			}
			return "an answer", nil
		},
		// Registered out of order; the summary lists them sorted.
		Scorers: []eval.Scorer{fixedScorer("zeta", false, 0.25), fixedScorer("alpha", false, 0.5), fixedScorer("mid", true, 1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	report.PrintSummary(&buf)
	out := buf.String()

	for _, want := range []string{
		"Cases:    2  (pass 0, fail 1, error 1)",
		"[ERR ] boom",
		"subject failed: xxx", // newline flattened
		"…",                   // long error truncated
		`[FAIL] weak                     actual="an answer"  failed: alpha(0.50), zeta(0.25)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, long) {
		t.Error("the full long error must not be printed")
	}
	a, m, z := strings.Index(out, "  alpha "), strings.Index(out, "  mid "), strings.Index(out, "  zeta ")
	if a < 0 || m < 0 || z < 0 || a >= m || m >= z {
		t.Errorf("aggregates not sorted by name (alpha=%d mid=%d zeta=%d):\n%s", a, m, z, out)
	}
}

func TestPrintSummary_FailedCaseWithoutScores(t *testing.T) {
	t.Parallel()
	// A report decoded from JSON may hold a failed case with no scores.
	r := &eval.Report{
		Dataset: "ds", Version: "1",
		Cases:  []eval.CaseResult{{Case: eval.Case{ID: "bare"}, Actual: "a"}},
		Failed: 1,
	}
	var buf bytes.Buffer
	r.PrintSummary(&buf)
	if !strings.Contains(buf.String(), `[FAIL] bare                     actual="a"  `+"\n") {
		t.Errorf("summary:\n%s", buf.String())
	}
}

func TestReport_WriteJSONRoundTrip(t *testing.T) {
	t.Parallel()
	report, err := eval.Run(context.Background(), eval.Config{
		Dataset: eval.Dataset{Name: "json", Version: "7", Cases: []eval.Case{{ID: "a", Input: "q", Expected: "yes"}}},
		Subject: func(context.Context, string) (string, error) { return "yes", nil },
		Scorers: []eval.Scorer{eval.ExactMatch{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := report.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "\n  \"dataset\": \"json\"") {
		t.Errorf("output is not indented JSON:\n%s", buf.String())
	}
	var back eval.Report
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil {
		t.Fatal(err)
	}
	if back.Dataset != "json" || back.Version != "7" || back.Passed != 1 || len(back.Cases) != 1 ||
		!back.Cases[0].Scores["exact_match"].Pass || back.Aggregates["exact_match"].Mean != 1 {
		t.Errorf("round-tripped report = %+v", back)
	}
}

func TestReport_PassRateOfEmptyReport(t *testing.T) {
	t.Parallel()
	r := &eval.Report{}
	if got := r.PassRate(); got != 0 {
		t.Errorf("PassRate = %v, want 0", got)
	}
	if r.Meets(0.5) {
		t.Error("an empty report must not meet a positive threshold")
	}
}

func TestNamed_DisambiguatesScorers(t *testing.T) {
	t.Parallel()
	strict := eval.Named("exact_strict", eval.ExactMatch{CaseSensitive: true})
	if strict.Name() != "exact_strict" {
		t.Errorf("Name = %q", strict.Name())
	}
	report, err := eval.Run(context.Background(), eval.Config{
		Dataset: eval.Dataset{Name: "x", Version: "1", Cases: []eval.Case{{ID: "a", Input: "q", Expected: "Paris"}}},
		Subject: func(context.Context, string) (string, error) { return "paris", nil },
		Scorers: []eval.Scorer{eval.ExactMatch{}, strict},
	})
	if err != nil {
		t.Fatalf("two ExactMatch scorers, one renamed, must be accepted: %v", err)
	}
	scores := report.Cases[0].Scores
	if !scores["exact_match"].Pass || scores["exact_strict"].Pass {
		t.Errorf("scores = %+v, want the folded match to pass and the strict one to fail", scores)
	}
}

func TestRun_TimeoutPerCaseCountsAsError(t *testing.T) {
	t.Parallel()
	report, err := eval.Run(context.Background(), eval.Config{
		Dataset:        eval.Dataset{Name: "x", Version: "1", Cases: []eval.Case{{ID: "slow", Input: "q"}}},
		TimeoutPerCase: 10 * time.Millisecond,
		Subject: func(ctx context.Context, _ string) (string, error) {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Minute): // failure guard only
				return "late", nil
			}
		},
		Scorers: []eval.Scorer{eval.Contains{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := report.Cases[0]
	if report.Errored != 1 || c.Pass || !strings.Contains(c.Err, context.DeadlineExceeded.Error()) {
		t.Errorf("case = %+v, errored = %d; want a deadline error", c, report.Errored)
	}
	if len(c.Scores) != 0 {
		t.Errorf("scorers must not run on an errored case: %+v", c.Scores)
	}
}
