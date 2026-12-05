package breaker

import (
	"errors"
	"testing"
	"time"
)

func TestBreakerOpensProbesAndCloses(t *testing.T) {
	now := time.Unix(0, 0)
	b := New(3, time.Second)
	b.now = func() time.Time { return now }
	fail := errors.New("down")
	for i := 0; i < 3; i++ {
		if err := b.Do(func() error { return fail }); !errors.Is(err, fail) {
			t.Fatalf("call %d: got %v", i, err)
		}
	}
	if b.State() != Open {
		t.Fatalf("want open, got %v", b.State())
	}
	called := false
	if err := b.Do(func() error { called = true; return nil }); !errors.Is(err, ErrOpen) || called {
		t.Fatalf("open breaker must fail fast, got %v called=%v", err, called)
	}
	now = now.Add(time.Second)
	if err := b.Do(func() error { return fail }); !errors.Is(err, fail) {
		t.Fatalf("probe: got %v", err)
	}
	if b.State() != Open {
		t.Fatalf("failed probe must re-open, got %v", b.State())
	}
	now = now.Add(time.Second)
	if err := b.Do(func() error { return nil }); err != nil {
		t.Fatalf("probe: got %v", err)
	}
	if b.State() != Closed {
		t.Fatalf("successful probe must close, got %v", b.State())
	}
}

func TestSuccessResetsFailureCount(t *testing.T) {
	b := New(2, time.Second)
	fail := errors.New("x")
	_ = b.Do(func() error { return fail })
	_ = b.Do(func() error { return nil })
	_ = b.Do(func() error { return fail })
	if b.State() != Closed {
		t.Fatalf("non-consecutive failures must not open, got %v", b.State())
	}
}
