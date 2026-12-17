package partner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/platform"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/resilience"
)

func testPartner(h http.Handler) (platform.Partner, func()) {
	server := httptest.NewServer(h)
	return platform.Partner{Name: "partner-flaky", BaseURL: server.URL}, server.Close
}

func testClient(t *testing.T, timeout time.Duration, options resilience.Options) *Client {
	t.Helper()
	client, err := NewClient(timeout, options, nil)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func testBreakerOptions() resilience.Options {
	return resilience.Options{
		FailureThreshold: 3,
		FailureWindow:    10 * time.Second,
		OpenDuration:     10 * time.Second,
	}
}

func TestQuoteReadsThePartnerResponse(t *testing.T) {
	var path, contentType string
	var received map[string]any

	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, contentType = r.URL.Path, r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &received)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"partner":"ignored","quote_id":"q-1","premium_cents":123456,` +
			`"currency":"BRL","coverage_cents":5000000,"valid_for_seconds":300}`))
	}))
	defer closeServer()

	quote, err := testClient(t, time.Second, testBreakerOptions()).
		Quote(context.Background(), p, map[string]string{"broker": "corretora-a"})
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}

	if path != "/quotes" {
		t.Errorf("path %q, want /quotes", path)
	}
	if contentType != "application/json" {
		t.Errorf("Content-Type %q, want application/json", contentType)
	}
	if received["broker"] != "corretora-a" {
		t.Errorf("partner received broker %v, want corretora-a", received["broker"])
	}
	if quote.PremiumCents != 123456 || quote.QuoteID != "q-1" {
		t.Errorf("quote read incorrectly: %+v", quote)
	}
	if quote.Partner != "partner-flaky" {
		t.Errorf("partner %q, want partner-flaky", quote.Partner)
	}
}

func TestQuoteIdentifiesThePartnerThatFailed(t *testing.T) {
	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"partner unavailable"}`, http.StatusServiceUnavailable)
	}))
	defer closeServer()

	_, err := testClient(t, time.Second, testBreakerOptions()).
		Quote(context.Background(), p, map[string]string{})
	if err == nil {
		t.Fatal("a 503 from the partner was treated as success")
	}

	var failure *Error
	if !errors.As(err, &failure) {
		t.Fatalf("error %v is not a *partner.Error", err)
	}
	if failure.Partner != "partner-flaky" || failure.Status != http.StatusServiceUnavailable {
		t.Fatalf("error does not identify the failure: %+v", failure)
	}
}

func TestQuoteFailsOnUnreadableResponse(t *testing.T) {
	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer closeServer()

	if _, err := testClient(t, time.Second, testBreakerOptions()).
		Quote(context.Background(), p, map[string]string{}); err == nil {
		t.Fatal("unreadable response was accepted")
	}
}

func TestQuoteHonoursCancellation(t *testing.T) {
	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer closeServer()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := testClient(t, time.Second, testBreakerOptions()).
		Quote(ctx, p, map[string]string{}); err == nil {
		t.Fatal("cancelled context did not interrupt the call")
	}
}

func TestQuoteTimeoutCountsAsPartnerFailure(t *testing.T) {
	release := make(chan struct{})
	p, closeServer := testPartner(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	defer func() {
		close(release)
		closeServer()
	}()

	options := testBreakerOptions()
	options.FailureThreshold = 1
	client := testClient(t, 25*time.Millisecond, options)
	_, err := client.Quote(context.Background(), p, map[string]string{})
	if err == nil {
		t.Fatal("slow partner did not time out")
	}
	breaker, err := client.breaker(p.Name)
	if err != nil {
		t.Fatalf("breaker: %v", err)
	}
	if breaker.State() != resilience.Open {
		t.Fatalf("state %s after timeout, want open", breaker.State())
	}
}

func TestOpenBreakerDoesNotCallPartner(t *testing.T) {
	var calls atomic.Int32
	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer closeServer()

	options := testBreakerOptions()
	options.FailureThreshold = 1
	client := testClient(t, time.Second, options)
	if _, err := client.Quote(context.Background(), p, map[string]string{}); err == nil {
		t.Fatal("503 was treated as success")
	}
	if _, err := client.Quote(context.Background(), p, map[string]string{}); err == nil {
		t.Fatal("open circuit was treated as success")
	}
	if calls.Load() != 1 {
		t.Fatalf("partner received %d calls, want only the initial failing call", calls.Load())
	}
}

func TestBreakerStateIsIsolatedPerPartner(t *testing.T) {
	var calls atomic.Int32
	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"quote_id":"q-1","premium_cents":123,"currency":"BRL",` +
			`"coverage_cents":1000,"valid_for_seconds":300}`))
	}))
	defer closeServer()

	options := testBreakerOptions()
	options.FailureThreshold = 1
	client := testClient(t, time.Second, options)
	if _, err := client.Quote(context.Background(), p, map[string]string{}); err == nil {
		t.Fatal("first partner failure was treated as success")
	}
	if _, err := client.Quote(context.Background(), p, map[string]string{}); err == nil {
		t.Fatal("first partner's open breaker allowed another call")
	}

	otherPartner := p
	otherPartner.Name = "partner-slow"
	if _, err := client.Quote(context.Background(), otherPartner, map[string]string{}); err != nil {
		t.Fatalf("independent partner breaker: %v", err)
	}
	otherBreaker, err := client.breaker(otherPartner.Name)
	if err != nil {
		t.Fatalf("other breaker: %v", err)
	}
	if otherBreaker.State() != resilience.Closed {
		t.Fatalf("other partner state %s, want closed", otherBreaker.State())
	}
	if calls.Load() != 2 {
		t.Fatalf("shared test server received %d calls, want failed call and independent partner call", calls.Load())
	}
}

func TestHalfOpenBreakerAllowsOneProbeAndClosesOnSuccess(t *testing.T) {
	clock := &fakePartnerClock{now: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
	var calls atomic.Int32
	p, closeServer := testPartner(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"quote_id":"q-1","premium_cents":123,"currency":"BRL",` +
			`"coverage_cents":1000,"valid_for_seconds":300}`))
	}))
	defer closeServer()

	options := testBreakerOptions()
	options.FailureThreshold = 1
	options.OpenDuration = 5 * time.Second
	options.Clock = clock
	client := testClient(t, time.Second, options)
	if _, err := client.Quote(context.Background(), p, map[string]string{}); err == nil {
		t.Fatal("first 503 was treated as success")
	}
	clock.Advance(5 * time.Second)
	if _, err := client.Quote(context.Background(), p, map[string]string{}); err != nil {
		t.Fatalf("half-open recovery probe: %v", err)
	}
	breaker, err := client.breaker(p.Name)
	if err != nil {
		t.Fatalf("breaker: %v", err)
	}
	if breaker.State() != resilience.Closed {
		t.Fatalf("state %s after successful probe, want closed", breaker.State())
	}
	if calls.Load() != 2 {
		t.Fatalf("partner received %d calls, want two", calls.Load())
	}
}

type fakePartnerClock struct {
	now time.Time
}

func (c *fakePartnerClock) Now() time.Time { return c.now }

func (c *fakePartnerClock) Advance(duration time.Duration) { c.now = c.now.Add(duration) }
