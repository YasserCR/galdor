package provider_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YasserCR/galdor/pkg/provider"
)

// scriptedStreamProv returns the configured Stream errors in order; a
// nil entry yields a working reader. It counts calls so tests can assert
// how many construction attempts the retry wrapper made.
type scriptedStreamProv struct {
	errs  []error
	calls atomic.Int32
}

// okReader is the StreamReader handed back on a successful attempt.
type okReader struct{}

func (okReader) Recv(context.Context) (provider.Event, error) {
	return provider.Event{Type: provider.EventMessageStop}, nil
}
func (okReader) Close() error { return nil }

func (*scriptedStreamProv) Name() string { return "scripted-stream" }
func (*scriptedStreamProv) Capabilities() provider.Capabilities {
	return provider.Capabilities{Streaming: true, ToolCalling: true}
}
func (*scriptedStreamProv) Generate(context.Context, provider.Request) (*provider.Response, error) {
	return nil, provider.ErrUnsupported
}

func (p *scriptedStreamProv) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	i := int(p.calls.Add(1)) - 1
	if i >= len(p.errs) {
		return nil, errors.New("scripted: plan exhausted")
	}
	if p.errs[i] != nil {
		return nil, p.errs[i]
	}
	return okReader{}, nil
}

func fastRetry() provider.RetryConfig {
	return provider.RetryConfig{MaxAttempts: 3, InitialDelay: time.Millisecond, Multiplier: 1, Jitter: -1}
}

func TestRetry_PassesThroughNameAndCapabilities(t *testing.T) {
	t.Parallel()
	inner := &scriptedStreamProv{}
	wrapped := provider.Retry(inner, provider.RetryConfig{})
	if got := wrapped.Name(); got != "scripted-stream" {
		t.Errorf("Name = %q, want the inner provider's name", got)
	}
	if got := wrapped.Capabilities(); got != inner.Capabilities() {
		t.Errorf("Capabilities = %+v, want %+v", got, inner.Capabilities())
	}
}

func TestRetry_Stream(t *testing.T) {
	t.Parallel()
	rateLimited := &provider.APIError{Kind: provider.ErrRateLimited}
	server := &provider.APIError{Kind: provider.ErrServer}
	auth := &provider.APIError{Kind: provider.ErrAuth}

	cases := []struct {
		name      string
		errs      []error
		wantErr   error // nil means success
		wantCalls int32
		wantRetry int // OnRetry invocations
	}{
		{name: "first attempt succeeds", errs: []error{nil}, wantCalls: 1},
		{name: "transient then success", errs: []error{rateLimited, server, nil}, wantCalls: 3, wantRetry: 2},
		{name: "non-retryable returned at once", errs: []error{auth, nil}, wantErr: provider.ErrAuth, wantCalls: 1},
		{name: "attempts exhausted", errs: []error{server, server, server, nil}, wantErr: provider.ErrServer, wantCalls: 3, wantRetry: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := &scriptedStreamProv{errs: tc.errs}
			cfg := fastRetry()
			var retries []int
			cfg.OnRetry = func(attempt int, delay time.Duration, err error) {
				if delay != time.Millisecond {
					t.Errorf("planned delay = %v, want 1ms", delay)
				}
				if !provider.IsRetryable(err) {
					t.Errorf("OnRetry got non-retryable error %v", err)
				}
				retries = append(retries, attempt)
			}
			sr, err := provider.Retry(p, cfg).Stream(context.Background(), provider.Request{})
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				if sr == nil {
					t.Fatal("nil StreamReader on success")
				}
				ev, rerr := sr.Recv(context.Background())
				if rerr != nil || ev.Type != provider.EventMessageStop {
					t.Errorf("reader not the inner one: ev=%+v err=%v", ev, rerr)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want errors.Is %v", err, tc.wantErr)
			}
			if got := p.calls.Load(); got != tc.wantCalls {
				t.Errorf("calls = %d, want %d", got, tc.wantCalls)
			}
			if len(retries) != tc.wantRetry {
				t.Errorf("OnRetry fired %d times, want %d", len(retries), tc.wantRetry)
			}
			for i, a := range retries {
				if a != i+2 {
					t.Errorf("OnRetry attempt[%d] = %d, want %d", i, a, i+2)
				}
			}
		})
	}
}

func TestRetry_StreamRetryAfterAboveMaxDelayGivesUp(t *testing.T) {
	t.Parallel()
	p := &scriptedStreamProv{errs: []error{
		&provider.APIError{Kind: provider.ErrRateLimited, RetryAfter: 3600},
		nil,
	}}
	cfg := fastRetry()
	cfg.MaxDelay = 10 * time.Millisecond
	cfg.OnRetry = func(int, time.Duration, error) { t.Error("OnRetry must not fire when giving up") }
	_, err := provider.Retry(p, cfg).Stream(context.Background(), provider.Request{})
	if !errors.Is(err, provider.ErrRateLimited) {
		t.Fatalf("err = %v, want wrapped ErrRateLimited", err)
	}
	if got := p.calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
}

func TestRetry_StreamCanceledContext(t *testing.T) {
	t.Parallel()
	t.Run("before first attempt", func(t *testing.T) {
		t.Parallel()
		p := &scriptedStreamProv{errs: []error{nil}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := provider.Retry(p, fastRetry()).Stream(ctx, provider.Request{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got := p.calls.Load(); got != 0 {
			t.Errorf("calls = %d, want 0 (no attempt on a canceled context)", got)
		}
	})
	t.Run("during backoff sleep", func(t *testing.T) {
		t.Parallel()
		p := &scriptedStreamProv{errs: []error{&provider.APIError{Kind: provider.ErrServer}, nil}}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cfg := fastRetry()
		cfg.InitialDelay = time.Hour
		cfg.MaxDelay = time.Hour
		cfg.OnRetry = func(int, time.Duration, error) { cancel() }
		_, err := provider.Retry(p, cfg).Stream(ctx, provider.Request{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if got := p.calls.Load(); got != 1 {
			t.Errorf("calls = %d, want 1", got)
		}
	})
}

func TestRetry_GenerateCanceledBeforeFirstAttempt(t *testing.T) {
	t.Parallel()
	p := &scriptedRetryProv{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := provider.Retry(p, fastRetry()).Generate(ctx, provider.Request{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := p.calls.Load(); got != 0 {
		t.Errorf("calls = %d, want 0", got)
	}
}

// plannedDelay runs one failing Generate with cfg and returns the delay
// the wrapper planned for the first retry. The context is canceled from
// OnRetry so no real sleep happens.
func plannedDelay(t *testing.T, cfg provider.RetryConfig, failure error) time.Duration {
	t.Helper()
	p := &scriptedRetryProv{responses: []scriptedResponse{{err: failure}, {err: failure}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var planned time.Duration
	fired := false
	cfg.OnRetry = func(_ int, d time.Duration, _ error) {
		planned, fired = d, true
		cancel()
	}
	_, err := provider.Retry(p, cfg).Generate(ctx, provider.Request{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled from the canceled sleep", err)
	}
	if !fired {
		t.Fatal("OnRetry never fired")
	}
	return planned
}

func TestRetry_DelayBounds(t *testing.T) {
	t.Parallel()
	server := &provider.APIError{Kind: provider.ErrServer}

	t.Run("initial delay above MaxDelay is capped", func(t *testing.T) {
		t.Parallel()
		got := plannedDelay(t, provider.RetryConfig{
			MaxAttempts: 2, InitialDelay: time.Hour, MaxDelay: 5 * time.Millisecond, Jitter: -1,
		}, server)
		if got != 5*time.Millisecond {
			t.Errorf("delay = %v, want MaxDelay 5ms", got)
		}
	})

	t.Run("huge Retry-After is clamped to 24h before the MaxDelay check", func(t *testing.T) {
		t.Parallel()
		got := plannedDelay(t, provider.RetryConfig{
			MaxAttempts: 2, MaxDelay: 1000 * time.Hour, Jitter: -1,
		}, &provider.APIError{Kind: provider.ErrRateLimited, RetryAfter: 1 << 40})
		if got != 24*time.Hour {
			t.Errorf("delay = %v, want 24h", got)
		}
	})

	t.Run("jittered Retry-After never exceeds MaxDelay", func(t *testing.T) {
		t.Parallel()
		for range 20 {
			got := plannedDelay(t, provider.RetryConfig{
				MaxAttempts: 2, MaxDelay: time.Second, Jitter: 1,
			}, &provider.APIError{Kind: provider.ErrRateLimited, RetryAfter: 1})
			if got != time.Second {
				t.Fatalf("delay = %v, want exactly 1s (floor = Retry-After, cap = MaxDelay)", got)
			}
		}
	})

	t.Run("jitter above 1 is clamped on the Retry-After path", func(t *testing.T) {
		t.Parallel()
		for range 20 {
			got := plannedDelay(t, provider.RetryConfig{
				MaxAttempts: 2, MaxDelay: time.Hour, Jitter: 50,
			}, &provider.APIError{Kind: provider.ErrRateLimited, RetryAfter: 1})
			if got < time.Second || got > 2*time.Second {
				t.Fatalf("delay = %v, want within [1s, 2s] (jitter clamped to 1)", got)
			}
		}
	})

	t.Run("jitter above 1 is clamped on the exponential path", func(t *testing.T) {
		t.Parallel()
		for range 20 {
			got := plannedDelay(t, provider.RetryConfig{
				MaxAttempts: 2, InitialDelay: time.Second, MaxDelay: time.Hour, Jitter: 50,
			}, server)
			if got < 0 || got > 2*time.Second {
				t.Fatalf("delay = %v, want within [0, 2s] (jitter clamped to 1)", got)
			}
		}
	})
}
