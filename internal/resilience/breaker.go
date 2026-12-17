package resilience

import (
	"fmt"
	"sync"
	"time"
)

type State uint8

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	case HalfOpen:
		return "half_open"
	default:
		return fmt.Sprintf("unknown(%d)", s)
	}
}

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Options struct {
	FailureThreshold int
	FailureWindow    time.Duration
	OpenDuration     time.Duration
	Clock            Clock
	OnStateChange    func(from, to State)
}

type Breaker struct {
	mu            sync.Mutex
	state         State
	failures      []time.Time
	openedAt      time.Time
	probeInFlight bool
	options       Options
}

func New(options Options) (*Breaker, error) {
	if options.FailureThreshold < 1 {
		return nil, fmt.Errorf("breaker failure threshold must be positive")
	}
	if options.FailureWindow <= 0 {
		return nil, fmt.Errorf("breaker failure window must be positive")
	}
	if options.OpenDuration <= 0 {
		return nil, fmt.Errorf("breaker open duration must be positive")
	}
	if options.Clock == nil {
		options.Clock = realClock{}
	}
	return &Breaker{options: options}, nil
}

func (b *Breaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.options.Clock.Now()
	if b.state == Open && now.Sub(b.openedAt) >= b.options.OpenDuration {
		b.transition(HalfOpen)
	}

	switch b.state {
	case Closed:
		return true
	case Open:
		return false
	case HalfOpen:
		if b.probeInFlight {
			return false
		}
		b.probeInFlight = true
		return true
	default:
		return false
	}
}

func (b *Breaker) RecordSuccess() {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case Closed:
		b.failures = b.failures[:0]
	case HalfOpen:
		b.probeInFlight = false
		b.failures = b.failures[:0]
		b.transition(Closed)
	}
}

func (b *Breaker) RecordFailure() {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.options.Clock.Now()
	if b.state == HalfOpen {
		b.probeInFlight = false
		b.openedAt = now
		b.transition(Open)
		return
	}
	if b.state != Closed {
		return
	}

	firstRecent := 0
	for firstRecent < len(b.failures) &&
		now.Sub(b.failures[firstRecent]) > b.options.FailureWindow {
		firstRecent++
	}
	if firstRecent > 0 {
		b.failures = append([]time.Time(nil), b.failures[firstRecent:]...)
	}
	b.failures = append(b.failures, now)
	if len(b.failures) >= b.options.FailureThreshold {
		b.openedAt = now
		b.transition(Open)
	}
}

func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *Breaker) transition(next State) {
	if b.state == next {
		return
	}
	previous := b.state
	b.state = next
	if b.options.OnStateChange != nil {
		b.options.OnStateChange(previous, next)
	}
}
