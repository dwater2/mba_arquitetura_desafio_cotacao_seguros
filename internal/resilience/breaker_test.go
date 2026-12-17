package resilience

import (
	"testing"
	"time"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Advance(duration time.Duration) { c.now = c.now.Add(duration) }

func TestBreakerOpensBlocksCallsAndClosesAfterSuccessfulProbe(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
	var transitions [][2]State
	breaker, err := New(Options{
		FailureThreshold: 3,
		FailureWindow:    10 * time.Second,
		OpenDuration:     10 * time.Second,
		Clock:            clock,
		OnStateChange: func(from, to State) {
			transitions = append(transitions, [2]State{from, to})
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for i := 0; i < 3; i++ {
		if !breaker.Allow() {
			t.Fatalf("call %d was rejected while closed", i+1)
		}
		breaker.RecordFailure()
	}
	if breaker.State() != Open {
		t.Fatalf("state %s, want open", breaker.State())
	}
	if breaker.Allow() {
		t.Fatal("open breaker allowed a partner call")
	}

	clock.Advance(10 * time.Second)
	if !breaker.Allow() {
		t.Fatal("half-open breaker rejected its recovery probe")
	}
	if breaker.State() != HalfOpen {
		t.Fatalf("state %s, want half_open", breaker.State())
	}
	if breaker.Allow() {
		t.Fatal("half-open breaker allowed more than one concurrent probe")
	}

	breaker.RecordSuccess()
	if breaker.State() != Closed {
		t.Fatalf("state %s after successful probe, want closed", breaker.State())
	}

	want := [][2]State{{Closed, Open}, {Open, HalfOpen}, {HalfOpen, Closed}}
	if len(transitions) != len(want) {
		t.Fatalf("got %v transitions, want %v", transitions, want)
	}
	for i := range want {
		if transitions[i] != want[i] {
			t.Errorf("transition %d = %v, want %v", i, transitions[i], want[i])
		}
	}
}

func TestBreakerReopensWhenTheHalfOpenProbeFails(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
	breaker, err := New(Options{
		FailureThreshold: 1,
		FailureWindow:    time.Second,
		OpenDuration:     5 * time.Second,
		Clock:            clock,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if !breaker.Allow() {
		t.Fatal("initial call was rejected")
	}
	breaker.RecordFailure()
	clock.Advance(5 * time.Second)
	if !breaker.Allow() {
		t.Fatal("recovery probe was rejected")
	}
	breaker.RecordFailure()
	if breaker.State() != Open || breaker.Allow() {
		t.Fatal("failed half-open probe did not reopen the circuit")
	}
}

func TestBreakerFailureWindowExpiresOldFailures(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
	breaker, err := New(Options{
		FailureThreshold: 2,
		FailureWindow:    10 * time.Second,
		OpenDuration:     time.Second,
		Clock:            clock,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if !breaker.Allow() {
		t.Fatal("initial call was rejected")
	}
	breaker.RecordFailure()
	clock.Advance(11 * time.Second)
	if !breaker.Allow() {
		t.Fatal("second call was rejected")
	}
	breaker.RecordFailure()
	if breaker.State() != Closed {
		t.Fatalf("state %s, want closed after the first failure expired", breaker.State())
	}
}
