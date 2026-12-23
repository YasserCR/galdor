package provider

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSleepCtx(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	// A non-positive duration returns at once, even on a canceled context.
	for _, d := range []time.Duration{0, -time.Second} {
		if err := sleepCtx(canceled, d); err != nil {
			t.Errorf("sleepCtx(canceled, %v) = %v, want nil", d, err)
		}
	}
	if err := sleepCtx(canceled, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepCtx(canceled, 1h) = %v, want context.Canceled", err)
	}
	if err := sleepCtx(context.Background(), time.Microsecond); err != nil {
		t.Errorf("sleepCtx(bg, 1µs) = %v, want nil", err)
	}
}

func TestApplyJitter_NonPositiveInputsUnchanged(t *testing.T) {
	t.Parallel()
	cases := []struct {
		d time.Duration
		j float64
	}{
		{time.Second, 0},
		{time.Second, -1},
		{0, 0.5},
		{-time.Second, 0.5},
	}
	for _, tc := range cases {
		if got := applyJitter(tc.d, tc.j); got != tc.d {
			t.Errorf("applyJitter(%v, %v) = %v, want unchanged", tc.d, tc.j, got)
		}
		if got := applyJitterUp(tc.d, tc.j); got != tc.d {
			t.Errorf("applyJitterUp(%v, %v) = %v, want unchanged", tc.d, tc.j, got)
		}
	}
}
