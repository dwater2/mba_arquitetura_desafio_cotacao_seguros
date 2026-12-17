package partner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/platform"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/resilience"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type Quote struct {
	Partner         string `json:"partner"`
	QuoteID         string `json:"quote_id"`
	PremiumCents    int64  `json:"premium_cents"`
	Currency        string `json:"currency"`
	CoverageCents   int64  `json:"coverage_cents"`
	ValidForSeconds int64  `json:"valid_for_seconds"`
}

type Client struct {
	http           *http.Client
	breakerOptions resilience.Options
	onStateChange  func(string, resilience.State, resilience.State)
	breakersMu     sync.Mutex
	breakers       map[string]*resilience.Breaker
}

func NewClient(
	timeout time.Duration,
	breakerOptions resilience.Options,
	onStateChange func(string, resilience.State, resilience.State),
) (*Client, error) {
	if timeout <= 0 {
		return nil, fmt.Errorf("partner timeout must be positive")
	}
	if _, err := resilience.New(breakerOptions); err != nil {
		return nil, err
	}
	return &Client{
		http: &http.Client{
			Timeout:   timeout,
			Transport: platform.InstrumentTransport(http.DefaultTransport),
		},
		breakerOptions: breakerOptions,
		onStateChange:  onStateChange,
		breakers:       make(map[string]*resilience.Breaker),
	}, nil
}

const responseLimit = 1 << 20

func (c *Client) Quote(ctx context.Context, p platform.Partner, request any) (Quote, error) {
	breaker, err := c.breaker(p.Name)
	if err != nil {
		return Quote{}, &Error{Partner: p.Name, Reason: err.Error()}
	}
	if !breaker.Allow() {
		trace.SpanFromContext(ctx).AddEvent("partner.breaker.short_circuit",
			trace.WithAttributes(attribute.String("partner", p.Name)))
		return Quote{}, &Error{Partner: p.Name, Reason: "circuit breaker is open", CircuitOpen: true}
	}

	quote, err := c.quote(ctx, p, request)
	if err != nil {
		var failure *Error
		if ctx.Err() == nil && errors.As(err, &failure) && failure.DependencyFailure {
			breaker.RecordFailure()
		}
		return Quote{}, err
	}
	breaker.RecordSuccess()
	return quote, nil
}

func (c *Client) breaker(name string) (*resilience.Breaker, error) {
	c.breakersMu.Lock()
	defer c.breakersMu.Unlock()

	if existing := c.breakers[name]; existing != nil {
		return existing, nil
	}
	options := c.breakerOptions
	options.OnStateChange = func(from, to resilience.State) {
		if c.onStateChange != nil {
			c.onStateChange(name, from, to)
		}
	}
	breaker, err := resilience.New(options)
	if err != nil {
		return nil, fmt.Errorf("initialize breaker: %w", err)
	}
	c.breakers[name] = breaker
	if c.onStateChange != nil {
		c.onStateChange(name, resilience.Closed, resilience.Closed)
	}
	return breaker, nil
}

func (c *Client) quote(ctx context.Context, p platform.Partner, request any) (Quote, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return Quote{}, &Error{Partner: p.Name, Reason: fmt.Sprintf("invalid request: %v", err)}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/quotes", bytes.NewReader(body))
	if err != nil {
		return Quote{}, &Error{Partner: p.Name, Reason: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")

	response, err := c.http.Do(req)
	if err != nil {
		return Quote{}, &Error{Partner: p.Name, Reason: err.Error(), Cause: err, DependencyFailure: true}
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, responseLimit))
		return Quote{}, &Error{
			Partner:           p.Name,
			Status:            response.StatusCode,
			Reason:            fmt.Sprintf("partner replied %d", response.StatusCode),
			DependencyFailure: true,
		}
	}

	var quote Quote
	if err := json.NewDecoder(io.LimitReader(response.Body, responseLimit)).Decode(&quote); err != nil {
		return Quote{}, &Error{
			Partner:           p.Name,
			Reason:            fmt.Sprintf("unreadable response: %v", err),
			Cause:             err,
			DependencyFailure: true,
		}
	}

	quote.Partner = p.Name
	return quote, nil
}

type Error struct {
	Partner           string
	Status            int
	Reason            string
	CircuitOpen       bool
	DependencyFailure bool
	Cause             error
}

func (e *Error) Error() string {
	return fmt.Sprintf("partner %s: %s", e.Partner, e.Reason)
}

func (e *Error) Unwrap() error { return e.Cause }
