package testprovider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
)

func TestJSONResponses_PanicsOnUnmarshalableValue(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		msg, _ := r.(string)
		if !strings.Contains(msg, "cannot marshal scripted JSON") {
			t.Fatalf("recovered %v, want a marshal panic", r)
		}
	}()
	New(JSONResponses(make(chan int)))
	t.Fatal("JSONResponses did not panic")
}

func TestStream_ErrorsAtTheCallBoundary(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("rate limited")
	p := New(Errors(sentinel))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Stream(ctx, provider.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: err = %v", err)
	}
	if p.Remaining() != 1 {
		t.Fatalf("a cancelled call consumed the script: Remaining = %d", p.Remaining())
	}

	if s, err := p.Stream(context.Background(), provider.Request{}); !errors.Is(err, sentinel) || s != nil {
		t.Fatalf("scripted error: stream %v, err %v", s, err)
	}
	if _, err := p.Stream(context.Background(), provider.Request{}); !errors.Is(err, ErrScriptExhausted) || !strings.Contains(err.Error(), "at call 2") {
		t.Fatalf("exhausted: err = %v", err)
	}
	if got := len(p.Requests()); got != 2 {
		t.Fatalf("recorded %d requests, want 2 (the cancelled call is not recorded)", got)
	}
}

func TestStream_ModelOnMessageStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ req, want string }{{"", "test"}, {"m-9", "m-9"}} {
		p := New(Responses("x"))
		s, err := p.Stream(context.Background(), provider.Request{Model: c.req})
		if err != nil {
			t.Fatal(err)
		}
		ev, err := s.Recv(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if ev.Type != provider.EventMessageStart || ev.Model != c.want {
			t.Errorf("request model %q: first event %+v, want model %q", c.req, ev, c.want)
		}
	}
}

func TestStream_RecvHonorsContext(t *testing.T) {
	t.Parallel()
	p := New(Responses("x"))
	s, err := p.Stream(context.Background(), provider.Request{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, recvErr := s.Recv(ctx); !errors.Is(recvErr, context.Canceled) {
		t.Fatalf("Recv err = %v, want context.Canceled", recvErr)
	}
	// The stream is not advanced by a cancelled Recv.
	ev, err := s.Recv(context.Background())
	if err != nil || ev.Type != provider.EventMessageStart {
		t.Fatalf("next Recv = %+v, %v; want MessageStart", ev, err)
	}
}

func TestGenerate_ScriptedErrorThenExhaustion(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("boom")
	p := New(Errors(sentinel))
	if resp, err := p.Generate(context.Background(), provider.Request{}); !errors.Is(err, sentinel) || resp != nil {
		t.Fatalf("resp %v err %v", resp, err)
	}
	if _, err := p.Generate(context.Background(), provider.Request{}); !errors.Is(err, ErrScriptExhausted) {
		t.Fatalf("err = %v, want ErrScriptExhausted", err)
	}
}

// ProviderRaw is copied too, so a caller mutating it cannot change a
// later replay.
func TestGenerate_DeepCopiesProviderRaw(t *testing.T) {
	t.Parallel()
	p := New()
	resp := textResponse("x")
	resp.ProviderRaw = []byte(`{"id":"r1"}`)
	p.script = []step{{response: resp}}

	first, err := p.Generate(context.Background(), provider.Request{})
	if err != nil {
		t.Fatal(err)
	}
	first.ProviderRaw[0] = 'X'
	p.Reset()
	second, err := p.Generate(context.Background(), provider.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if string(second.ProviderRaw) != `{"id":"r1"}` {
		t.Fatalf("ProviderRaw poisoned across replays: %s", second.ProviderRaw)
	}
}
