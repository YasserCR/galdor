package builtins

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTime_ParseRejectsValueNotMatchingLayout(t *testing.T) {
	t.Parallel()
	tt := MustNewTimeTool()
	for _, in := range []TimeIn{
		{Operation: "parse", Value: "17/05/2026"},
		{Operation: "parse", Value: "2026-05-17", Layout: "2006-01-02 15:04"},
	} {
		_, err := tt.Execute(context.Background(), in)
		if err == nil || !strings.Contains(err.Error(), "time: parse:") {
			t.Errorf("%+v: err = %v, want a parse error", in, err)
		}
	}
}

// A value without an offset is read in the requested time zone.
func TestTime_ParseCustomLayoutInZone(t *testing.T) {
	t.Parallel()
	loc, err := time.LoadLocation("America/Guayaquil")
	if err != nil {
		t.Skipf("time zone data unavailable: %v", err)
	}
	tt := MustNewTimeTool()
	out, err := tt.Execute(context.Background(), TimeIn{
		Operation: "parse",
		Value:     "2026-05-17 07:30",
		Layout:    "2006-01-02 15:04",
		TZ:        "America/Guayaquil",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 5, 17, 7, 30, 0, 0, loc)
	if out.Unix != want.Unix() || out.Formatted != "2026-05-17T07:30:00-05:00" || out.TZ != "America/Guayaquil" {
		t.Fatalf("out = %+v, want unix %d", out, want.Unix())
	}
}
