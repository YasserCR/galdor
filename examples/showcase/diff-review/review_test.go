package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/eval"
	"github.com/YasserCR/galdor/pkg/guardrail"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/skill"
)

// TestEvalFromReplay runs the eval set against the model calls recorded
// in the fixture: no model is called, and every case must pass.
func TestEvalFromReplay(t *testing.T) {
	prov, err := kit.Replay(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Calls []struct {
			Model string `json:"model"`
		} `json:"calls"`
	}
	if jerr := json.Unmarshal(raw, &meta); jerr != nil || len(meta.Calls) == 0 {
		t.Fatalf("fixture: %v", jerr)
	}
	model := meta.Calls[0].Model

	r, err := NewReviewer(prov, model, "skills")
	if err != nil {
		t.Fatal(err)
	}
	ds, err := loadDataset()
	if err != nil {
		t.Fatal(err)
	}
	report, err := eval.Run(context.Background(), evalConfig(prov, model, r, ds))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range report.Cases {
		if !c.Pass {
			t.Errorf("%s failed: err=%q scores=%+v", c.Case.ID, c.Err, c.Scores)
		}
	}
}

// TestSecretNeverReachesModel checks that a diff adding a credential is
// refused before any model call, and that the refusal does not repeat
// the credential.
func TestSecretNeverReachesModel(t *testing.T) {
	called := false
	never := kit.Script(func(provider.Request) (*provider.Response, error) {
		called = true
		return kit.Reply("{}"), nil
	})
	r, err := NewReviewer(never, kit.ScriptedModel, "skills")
	if err != nil {
		t.Fatal(err)
	}
	diff, err := os.ReadFile("testdata/diffs/secret.diff")
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Review(context.Background(), string(diff))
	if !errors.Is(err, ErrSecret) {
		t.Fatalf("err = %v, want ErrSecret", err)
	}
	if called {
		t.Error("the model was called")
	}
	if strings.Contains(err.Error(), "AKIA") || strings.Contains(err.Error(), "EXAMPLEKEY") {
		t.Errorf("the refusal repeats the credential: %v", err)
	}
	if !strings.Contains(err.Error(), "config/aws.go:8") {
		t.Errorf("the refusal does not say where: %v", err)
	}
}

// TestFindingMustBeOnAddedLine checks the output guard: a review that
// points at a line the diff does not add is blocked.
func TestFindingMustBeOnAddedLine(t *testing.T) {
	ungrounded := kit.Script(func(provider.Request) (*provider.Response, error) {
		return kit.Reply(`{"summary": "x", "findings": [{"file": "store/users.go", "line": 3, "severity": "high", "message": "imports fmt"}]}`), nil
	})
	r, err := NewReviewer(ungrounded, kit.ScriptedModel, "skills")
	if err != nil {
		t.Fatal(err)
	}
	diff, err := os.ReadFile("testdata/diffs/sql-injection.diff")
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Review(context.Background(), string(diff))
	var block *guardrail.BlockError
	if !errors.As(err, &block) || block.Guard != "grounded-review" {
		t.Fatalf("err = %v, want a block by grounded-review", err)
	}
}

func TestParseDiff(t *testing.T) {
	diff, err := os.ReadFile("testdata/diffs/ignored-commit.diff")
	if err != nil {
		t.Fatal(err)
	}
	added, err := parseDiff(string(diff))
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 10 {
		t.Fatalf("got %d added lines, want 10", len(added))
	}
	first, last := added[0], added[len(added)-1]
	if first.File != "billing/invoice.go" || first.Line != 17 || last.Line != 28 || strings.TrimSpace(last.Text) != "_ = tx.Commit()" {
		t.Errorf("first = %+v, last = %+v", first, last)
	}
}

// TestWithLineNumbers checks that the model's message lists every added
// line with the number parseDiff gives it, and that the guards and the
// scripted model, which parse the message, still read the diff alone.
func TestWithLineNumbers(t *testing.T) {
	for _, name := range []string{"map-race", "ignored-commit", "sql-injection", "clean"} {
		diff, err := os.ReadFile("testdata/diffs/" + name + ".diff")
		if err != nil {
			t.Fatal(err)
		}
		added, err := parseDiff(string(diff))
		if err != nil {
			t.Fatal(err)
		}
		msg := withLineNumbers(string(diff), added)
		_, list, ok := strings.Cut(msg, addedListHeader+"\n")
		if !ok {
			t.Fatalf("%s: no list in the message", name)
		}
		lines := strings.Split(strings.TrimSuffix(list, "\n"), "\n")
		if len(lines) != len(added) {
			t.Fatalf("%s: %d list lines, want %d", name, len(lines), len(added))
		}
		for i, a := range added {
			if want := fmt.Sprintf("%s:%d: %s", a.File, a.Line, a.Text); lines[i] != want {
				t.Errorf("%s: list line %d = %q, want %q", name, i, lines[i], want)
			}
		}
		reparsed, err := parseDiff(msg)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(reparsed, added) {
			t.Errorf("%s: parseDiff of the message differs from parseDiff of the diff", name)
		}
	}
	added, _ := parseDiff(mustRead(t, "testdata/diffs/map-race.diff"))
	if msg := withLineNumbers(mustRead(t, "testdata/diffs/map-race.diff"), added); !strings.Contains(msg, "\ncache/warm.go:36: \t\t\tc.prices[id] = p\n") {
		t.Errorf("map-race: the racy write is not listed as cache/warm.go:36:\n%s", msg)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSkillsAreValid checks every bundled skill against the Agent Skills
// specification.
func TestSkillsAreValid(t *testing.T) {
	r, err := NewReviewer(scripted, kit.ScriptedModel, "skills")
	if err != nil {
		t.Fatal(err)
	}
	if w := r.Skills().Warnings(); len(w) > 0 {
		t.Errorf("warnings: %v", w)
	}
	for _, s := range r.Skills().Skills() {
		for _, err := range skill.Validate(s.Dir) {
			t.Errorf("%s: %v", s.Name, err)
		}
	}
	if got := r.Skills().Names(); strings.Join(got, ",") != "concurrency,go-errors,sql-safety" {
		t.Errorf("skills = %v", got)
	}
}
