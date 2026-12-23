package store

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestOpen_UnopenablePathFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cases := map[string]string{
		"directory":      dir,
		"missing parent": filepath.Join(dir, "no", "such", "dir", "traces.db"),
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := Open(context.Background(), path)
			if err == nil {
				_ = s.Close()
				t.Fatalf("Open(%q) succeeded, want error", path)
			}
			if !strings.Contains(err.Error(), "store: apply schema") {
				t.Errorf("error = %v, want it wrapped as a schema-apply failure", err)
			}
		})
	}
}

func TestOpenExisting_RejectsEmptyPath(t *testing.T) {
	t.Parallel()
	if _, err := OpenExisting(context.Background(), ""); err == nil {
		t.Fatal("expected error for empty path")
	}
}

func TestOpenExisting_MissingFileIsNotCreated(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "typo.db")
	s, err := OpenExisting(context.Background(), path)
	if err == nil {
		_ = s.Close()
		t.Fatal("expected error for a missing database")
	}
	// The message quotes the path with %q, which escapes backslashes in
	// Windows paths.
	if !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), strconv.Quote(path)) {
		t.Errorf("error = %v, want a 'does not exist' message naming the path", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("OpenExisting must not create the file; stat err = %v", statErr)
	}
}

func TestOpenExisting_StatFailureIsReported(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a path through a regular file reports not-exist on Windows")
	}
	file := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(file, "traces.db") // parent is a file: ENOTDIR
	s, err := OpenExisting(context.Background(), path)
	if err == nil {
		_ = s.Close()
		t.Fatal("expected error when stat fails")
	}
	if !strings.Contains(err.Error(), "store: stat") {
		t.Errorf("error = %v, want a stat failure", err)
	}
}

func TestOpenExisting_ReopensPersistedData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "traces.db")
	w, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if insErr := w.InsertSpans(ctx, []Span{
		{SpanID: "s1", TraceID: "t1", Name: "galdor.graph.run", StartTimeUnixNano: 1, EndTimeUnixNano: 2, RunID: "r1"},
	}); insErr != nil {
		t.Fatal(insErr)
	}
	if closeErr := w.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	r, err := OpenExisting(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	got, err := r.SpansForRun(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SpanID != "s1" {
		t.Fatalf("reopened store spans = %+v, want the persisted s1", got)
	}
}

func TestOpenExisting_InMemoryPassesThrough(t *testing.T) {
	t.Parallel()
	s, err := OpenExisting(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	n, err := s.SpanCount(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("SpanCount = %d, %v; want 0, nil", n, err)
	}
}

func TestDB_ExposesUnderlyingHandle(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	if err := s.InsertSpans(ctx, []Span{{SpanID: "a", TraceID: "t", Name: "n", StartTimeUnixNano: 1, EndTimeUnixNano: 2}}); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := s.DB().QueryRowContext(ctx, `SELECT name FROM spans WHERE span_id = 'a'`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "n" {
		t.Errorf("name via DB() = %q, want %q", name, "n")
	}
}

func TestCheckpoint_Modes(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	if err := s.InsertSpans(ctx, []Span{{SpanID: "a", TraceID: "t", Name: "n", StartTimeUnixNano: 1, EndTimeUnixNano: 2}}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		mode    string
		wantErr string
	}{
		{mode: ""},
		{mode: "passive"},
		{mode: "PASSIVE"},
		{mode: "full"},
		{mode: "RESTART"},
		{mode: "truncate"},
		{mode: "bogus", wantErr: `unknown mode "bogus"`},
		{mode: "PASSIVE); DROP TABLE spans; --", wantErr: "unknown mode"},
	}
	for _, c := range cases {
		err := s.Checkpoint(ctx, c.mode)
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("Checkpoint(%q) = %v, want nil", c.mode, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("Checkpoint(%q) = %v, want error containing %q", c.mode, err, c.wantErr)
		}
	}
	// The rejected mode must not have reached SQLite.
	if n, err := s.SpanCount(ctx); err != nil || n != 1 {
		t.Fatalf("SpanCount = %d, %v; want 1, nil", n, err)
	}
}

func TestCheckpoint_TruncateEmptiesWAL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "traces.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if insErr := s.InsertSpans(ctx, []Span{{SpanID: "a", TraceID: "t", Name: "n", StartTimeUnixNano: 1, EndTimeUnixNano: 2}}); insErr != nil {
		t.Fatal(insErr)
	}
	wal := path + "-wal"
	before, err := os.Stat(wal)
	if err != nil {
		t.Fatalf("expected a WAL sidecar after a write: %v", err)
	}
	if before.Size() == 0 {
		t.Fatal("WAL should hold the uncheckpointed write")
	}
	if cpErr := s.Checkpoint(ctx, "TRUNCATE"); cpErr != nil {
		t.Fatal(cpErr)
	}
	after, err := os.Stat(wal)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != 0 {
		t.Errorf("WAL size after TRUNCATE = %d, want 0", after.Size())
	}
	if n, err := s.SpanCount(ctx); err != nil || n != 1 {
		t.Fatalf("SpanCount after checkpoint = %d, %v; want 1, nil", n, err)
	}
}

func TestCheckpoint_InMemoryIsNoop(t *testing.T) {
	t.Parallel()
	s, err := Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Checkpoint(context.Background(), "TRUNCATE"); err != nil {
		t.Errorf("in-memory Checkpoint = %v, want nil", err)
	}
}
