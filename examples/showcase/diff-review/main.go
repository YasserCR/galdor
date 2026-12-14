// Command diff-review reviews a unified diff and reports problems on the
// lines it adds. It loads review skills on demand, refuses diffs that
// add credentials before any model sees them, checks that every finding
// points at an added line, and is graded by an eval that runs in CI from
// a replay fixture.
//
//	go run . testdata/diffs/sql-injection.diff
//	git -C /path/to/repo diff | go run .
//	go run . -eval      # run the eval set
//	go run . -record    # run the eval set and save its model calls
//
// It exits 1 when the review has a high-severity finding, and 2 when it
// refuses the diff. It runs on a scripted model unless LLM_PROVIDER and
// LLM_MODEL are set.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/eval"
)

func main() {
	skillsDir := flag.String("skills", "skills", "directory of review skills")
	asJSON := flag.Bool("json", false, "print the review as JSON")
	runEval := flag.Bool("eval", false, "run the eval set and print its report")
	record := flag.Bool("record", false, "run the eval set and save its model calls to "+fixturePath)
	flag.Parse()

	code, err := run(context.Background(), *skillsDir, *asJSON, *runEval, *record, flag.Arg(0))
	if err != nil {
		log.Print(err)
	}
	os.Exit(code)
}

func run(ctx context.Context, skillsDir string, asJSON, runEval, record bool, path string) (int, error) {
	prov, model, err := kit.Model(scripted)
	if err != nil {
		return 1, err
	}
	var rec *kit.Recorder
	if record {
		rec = kit.Record(prov)
		prov = rec
	}
	r, err := NewReviewer(prov, model, skillsDir)
	if err != nil {
		return 1, err
	}

	if runEval || record {
		ds, derr := loadDataset()
		if derr != nil {
			return 1, derr
		}
		cfg := evalConfig(prov, model, r, ds)
		if record {
			cfg.Parallel = 1 // a fixture in a stable order diffs cleanly
		}
		report, rerr := eval.Run(ctx, cfg)
		if rerr != nil {
			return 1, rerr
		}
		report.PrintSummary(os.Stdout)
		printFailures(report)
		if !report.Meets(1) {
			if record {
				return 1, errors.New("some cases failed; the fixture was not saved")
			}
			return 1, errors.New("some cases failed")
		}
		if record {
			if serr := rec.Save(fixturePath, fmt.Sprintf("%s run of %s@%s", model, ds.Name, ds.Version)); serr != nil {
				return 1, serr
			}
			fmt.Printf("saved %d model calls to %s\n", rec.Len(), fixturePath)
		}
		return 0, nil
	}

	var diff []byte
	if path == "" {
		diff, err = io.ReadAll(os.Stdin)
	} else {
		diff, err = os.ReadFile(path) // #nosec G304 -- the user names the diff to review
	}
	if err != nil {
		return 1, err
	}

	review, err := r.Review(ctx, string(diff))
	if errors.Is(err, ErrSecret) {
		fmt.Println("refused:", err)
		return 2, nil
	}
	if err != nil {
		return 1, err
	}

	if asJSON {
		out, _ := json.MarshalIndent(review, "", "  ")
		fmt.Println(string(out))
	} else {
		printReview(review)
	}
	for _, f := range review.Findings {
		if f.Severity == "high" {
			return 1, nil
		}
	}
	return 0, nil
}

func printReview(r Review) {
	fmt.Println(r.Summary)
	for _, f := range r.Findings {
		fmt.Printf("\n[%s] %s:%d (%s)\n  %s\n", f.Severity, f.File, f.Line, f.Skill, f.Message)
		if f.Suggestion != "" {
			fmt.Printf("  fix: %s\n", f.Suggestion)
		}
	}
}

// printFailures prints why each failing scorer failed.
func printFailures(r *eval.Report) {
	for _, c := range r.Cases {
		for name, sc := range c.Scores {
			if !sc.Pass {
				fmt.Printf("  %s / %s: %s\n", c.Case.ID, name, sc.Explanation)
			}
		}
		if c.Err != "" {
			fmt.Printf("  %s: %s\n", c.Case.ID, c.Err)
		}
	}
}
