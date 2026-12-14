package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/YasserCR/galdor/pkg/eval"
	"github.com/YasserCR/galdor/pkg/provider"
)

// datasetPath holds one case per diff. A case's input is the path of
// its diff, and its metadata names the line the review must flag (file,
// line, severity), or says the diff is clean.
const datasetPath = "testdata/reviews.json"

// fixturePath holds the model calls of a recorded eval run.
const fixturePath = "testdata/replay.json"

const judgeRubric = `The candidate is a code review of the diff in the input, as JSON findings.
Score 90 to 100 when it flags the problem the reference describes, at the line the reference names, explains why it matters, and suggests a fix. For a reference that says the diff has no problems, score 90 to 100 only for a review with no findings.
Lower the score for each finding that is wrong. Score below 50 when the review misses the reference's problem.
You are grading the review, not writing one: reply with the score only.`

// loadDataset reads the dataset and replaces each case's input, a path,
// with the diff it names.
func loadDataset() (eval.Dataset, error) {
	ds, err := eval.LoadDataset(datasetPath)
	if err != nil {
		return eval.Dataset{}, err
	}
	for i, c := range ds.Cases {
		diff, err := os.ReadFile(c.Input)
		if err != nil {
			return eval.Dataset{}, fmt.Errorf("case %s: %w", c.ID, err)
		}
		ds.Cases[i].Input = string(diff)
	}
	return ds, nil
}

// evalConfig reviews each case's diff and scores the review twice: by
// rule, then with an LLM judge.
func evalConfig(p provider.Provider, model string, r *Reviewer, ds eval.Dataset) eval.Config {
	subject := func(ctx context.Context, diff string) (string, error) {
		review, err := r.Review(ctx, diff)
		if err != nil {
			return "", err
		}
		out, err := json.MarshalIndent(review, "", "  ")
		return string(out), err
	}
	return eval.Config{
		Dataset:  ds,
		Subject:  subject,
		Parallel: 4,
		Scorers: []eval.Scorer{
			eval.ScorerFunc("located", scoreLocated),
			eval.LLMJudge{Provider: p, Model: model, Rubric: judgeRubric, NameOverride: "judge"},
		},
	}
}

// scoreLocated passes when the review flags the case's line with the
// case's severity, or, for a clean diff, reports nothing high or medium.
func scoreLocated(_ context.Context, c eval.Case, actual string) (eval.Score, error) {
	r, err := parseReview(actual)
	if err != nil {
		return eval.Score{Explanation: err.Error()}, nil
	}
	if c.Metadata["clean"] == "yes" {
		for _, f := range r.Findings {
			if f.Severity != "low" {
				return eval.Score{Explanation: fmt.Sprintf("clean diff, but %s:%d is flagged %s", f.File, f.Line, f.Severity)}, nil
			}
		}
		return eval.Score{Value: 1, Pass: true}, nil
	}
	line, err := strconv.Atoi(c.Metadata["line"])
	if err != nil {
		return eval.Score{}, fmt.Errorf("case %s: bad line: %w", c.ID, err)
	}
	for _, f := range r.Findings {
		if f.File == c.Metadata["file"] && f.Line == line {
			if f.Severity == c.Metadata["severity"] {
				return eval.Score{Value: 1, Pass: true}, nil
			}
			return eval.Score{Value: 0.5, Explanation: fmt.Sprintf("flagged %s, want %s", f.Severity, c.Metadata["severity"])}, nil
		}
	}
	return eval.Score{Explanation: fmt.Sprintf("%s:%s is not flagged", c.Metadata["file"], c.Metadata["line"])}, nil
}
