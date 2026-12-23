package eval_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/eval"
)

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadDataset_RejectsInvalidFiles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content string
		wantMsg string
	}{
		{"not JSON", `{"name":`, "decode"},
		{"missing name", `{"version":"1","cases":[{"id":"a"}]}`, "Dataset.Name is empty"},
		{"missing version", `{"name":"x","cases":[{"id":"a"}]}`, "Dataset.Version is empty"},
		{"no cases", `{"name":"x","version":"1","cases":[]}`, "Dataset.Cases is empty"},
		{"case without id", `{"name":"x","version":"1","cases":[{"id":"a"},{"input":"i"}]}`, "Cases[1].ID is empty"},
		{"duplicate id", `{"name":"x","version":"1","cases":[{"id":"a"},{"id":"a"}]}`, `duplicate Case.ID "a"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeFile(t, "ds.json", tc.content)
			_, err := eval.LoadDataset(path)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), tc.wantMsg) || !strings.Contains(err.Error(), path) {
				t.Errorf("err = %q, want it to name the file and contain %q", err, tc.wantMsg)
			}
		})
	}
}

func TestSaveDataset_RejectsInvalidDataset(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "out.json")
	err := eval.SaveDataset(eval.Dataset{Version: "1", Cases: []eval.Case{{ID: "a"}}}, path)
	if err == nil || !strings.Contains(err.Error(), "Dataset.Name is empty") {
		t.Fatalf("err = %v, want the validation error", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("an invalid dataset must not be written (stat err = %v)", statErr)
	}
}

func TestMustLoadDataset(t *testing.T) {
	t.Parallel()
	path := writeFile(t, "ok.json", `{"name":"smoke","version":"3","cases":[{"id":"a","input":"hi","expected":"hello"}]}`)
	d := eval.MustLoadDataset(path)
	if d.Name != "smoke" || d.Version != "3" || len(d.Cases) != 1 || d.Cases[0].Expected != "hello" {
		t.Errorf("dataset = %+v", d)
	}

	defer func() {
		r := recover()
		err, ok := r.(error)
		if !ok || !strings.Contains(err.Error(), "missing.json") {
			t.Fatalf("recovered %v, want the load error", r)
		}
	}()
	eval.MustLoadDataset(filepath.Join(t.TempDir(), "missing.json"))
	t.Fatal("MustLoadDataset must panic on a missing file")
}
