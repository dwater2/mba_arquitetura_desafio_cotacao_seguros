package quotation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/partner"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/platform"
)

var threePartners = []platform.Partner{
	{Name: "partner-slow", BaseURL: "http://slow"},
	{Name: "partner-flaky", BaseURL: "http://flaky"},
	{Name: "partner-degrading", BaseURL: "http://degrading"},
}

func validRequest() Request {
	r := Request{
		Driver:  Driver{Document: "12345678901", BirthYear: 1988},
		Vehicle: Vehicle{Plate: "ABC1D23", Model: "Gol 1.0", Year: 2020, ValueCents: 8500000},
	}
	if err := r.Normalize(); err != nil {
		panic(err)
	}
	return r
}

type fakeQuoter struct {
	delay      time.Duration
	premiums   map[string]int64
	failOn     string
	calls      []string
	requests   []any
	concurrent atomic.Int32
	peak       atomic.Int32
}

func (f *fakeQuoter) Quote(_ context.Context, p platform.Partner, request any) (partner.Quote, error) {
	if now := f.concurrent.Add(1); now > f.peak.Load() {
		f.peak.Store(now)
	}
	defer f.concurrent.Add(-1)

	f.calls = append(f.calls, p.Name)
	f.requests = append(f.requests, request)
	time.Sleep(f.delay)

	if p.Name == f.failOn {
		return partner.Quote{}, &partner.Error{Partner: p.Name, Status: 503, Reason: "partner answered 503"}
	}
	return partner.Quote{
		Partner:         p.Name,
		PremiumCents:    f.premiums[p.Name],
		Currency:        "BRL",
		ValidForSeconds: 300,
	}, nil
}

func defaultPremiums() map[string]int64 {
	return map[string]int64{"partner-slow": 180000, "partner-flaky": 90000, "partner-degrading": 120000}
}

func TestQuoteAggregatesTheThreePartnersSortedByPremium(t *testing.T) {
	quoter := &fakeQuoter{premiums: defaultPremiums()}
	response, err := NewService(threePartners, quoter).Quote(context.Background(), "corretora-a", validRequest())
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}

	if len(response.Quotes) != 3 {
		t.Fatalf("%d quotes, expected 3", len(response.Quotes))
	}
	expected := []string{"partner-flaky", "partner-degrading", "partner-slow"}
	for i, name := range expected {
		if response.Quotes[i].Partner != name {
			t.Errorf("quote %d is from %q, expected from %q", i, response.Quotes[i].Partner, name)
		}
	}
	if response.TenantID != "corretora-a" {
		t.Errorf("tenant_id %q, expected corretora-a", response.TenantID)
	}
}

func TestQuoteCallsThePartnersSerially(t *testing.T) {
	quoter := &fakeQuoter{delay: 40 * time.Millisecond, premiums: defaultPremiums()}

	start := time.Now()
	if _, err := NewService(threePartners, quoter).Quote(context.Background(), "corretora-a", validRequest()); err != nil {
		t.Fatalf("Quote: %v", err)
	}
	elapsed := time.Since(start)

	if minimum := 3 * quoter.delay; elapsed < minimum {
		t.Fatalf("aggregation took %s; serially it should take at least %s", elapsed, minimum)
	}
	if peak := quoter.peak.Load(); peak != 1 {
		t.Fatalf("%d concurrent calls at the peak, expected 1 (serial calls)", peak)
	}
}

func TestOnePartnerDownReturnsDegradedPartialQuotation(t *testing.T) {
	quoter := &fakeQuoter{premiums: defaultPremiums(), failOn: "partner-flaky"}

	response, err := NewService(threePartners, quoter).Quote(context.Background(), "corretora-a", validRequest())
	if err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if !response.Degraded || response.Source != "live" {
		t.Fatalf("response %+v is not identified as a degraded live quotation", response)
	}
	if len(response.Quotes) != 2 || len(response.UnavailablePartners) != 1 ||
		response.UnavailablePartners[0] != "partner-flaky" {
		t.Fatalf("unexpected partial quotation: %+v", response)
	}
	if last := quoter.calls[len(quoter.calls)-1]; last != "partner-degrading" {
		t.Errorf("last partner called was %q, expected partner-degrading after the failure", last)
	}
}

type memoryQuoteCache struct {
	values map[string][]partner.Quote
	keys   []string
}

type unavailableQuoteCache struct{}

func (unavailableQuoteCache) Get(context.Context, string) ([]partner.Quote, bool, error) {
	return nil, false, errors.New("Redis unavailable")
}

func (unavailableQuoteCache) Set(context.Context, string, []partner.Quote, time.Duration) error {
	return errors.New("Redis unavailable")
}

func (c *memoryQuoteCache) Get(_ context.Context, key string) ([]partner.Quote, bool, error) {
	c.keys = append(c.keys, key)
	quotes, ok := c.values[key]
	return quotes, ok, nil
}

func (c *memoryQuoteCache) Set(_ context.Context, key string, quotes []partner.Quote, _ time.Duration) error {
	if c.values == nil {
		c.values = make(map[string][]partner.Quote)
	}
	c.values[key] = append([]partner.Quote(nil), quotes...)
	return nil
}

func TestCacheIsTenantScopedAndServesOnlyCompleteQuotation(t *testing.T) {
	cacheStore := &memoryQuoteCache{}
	quoter := &fakeQuoter{premiums: defaultPremiums()}
	service := NewService(threePartners, quoter, Dependencies{
		Cache:       cacheStore,
		CacheTTL:    300 * time.Second,
		CacheSecret: []byte("test-secret"),
	})
	request := validRequest()

	first, err := service.Quote(context.Background(), "corretora-a", request)
	if err != nil {
		t.Fatalf("first quote: %v", err)
	}
	hit, err := service.Quote(context.Background(), "corretora-a", request)
	if err != nil {
		t.Fatalf("cached quote: %v", err)
	}
	otherTenant, err := service.Quote(context.Background(), "corretora-b", request)
	if err != nil {
		t.Fatalf("other tenant quote: %v", err)
	}

	if first.Source != "live" || hit.Source != "cache" || otherTenant.Source != "live" {
		t.Fatalf("unexpected sources: first=%q hit=%q otherTenant=%q",
			first.Source, hit.Source, otherTenant.Source)
	}
	if len(quoter.calls) != 6 {
		t.Errorf("partner calls %d, want 6 (three for each tenant, none for same-tenant hit)", len(quoter.calls))
	}
	if len(cacheStore.keys) != 3 || cacheStore.keys[0] != cacheStore.keys[1] ||
		cacheStore.keys[0] == cacheStore.keys[2] {
		t.Errorf("cache keys do not preserve tenant isolation: %v", cacheStore.keys)
	}
}

func TestPartialQuotationIsNotCached(t *testing.T) {
	cacheStore := &memoryQuoteCache{}
	quoter := &fakeQuoter{premiums: defaultPremiums(), failOn: "partner-flaky"}
	service := NewService(threePartners, quoter, Dependencies{
		Cache:       cacheStore,
		CacheTTL:    300 * time.Second,
		CacheSecret: []byte("test-secret"),
	})

	for i := 0; i < 2; i++ {
		response, err := service.Quote(context.Background(), "corretora-a", validRequest())
		if err != nil {
			t.Fatalf("quote %d: %v", i+1, err)
		}
		if !response.Degraded {
			t.Fatalf("quote %d was not marked degraded", i+1)
		}
	}
	if len(quoter.calls) != 6 {
		t.Fatalf("partial quotation was cached: partner calls %d, want 6", len(quoter.calls))
	}
	if len(cacheStore.values) != 0 {
		t.Fatalf("partial quotation created %d cache entries, want none", len(cacheStore.values))
	}
}

func TestCacheFailureFallsBackToLivePartners(t *testing.T) {
	quoter := &fakeQuoter{premiums: defaultPremiums()}
	service := NewService(threePartners, quoter, Dependencies{
		Cache:       unavailableQuoteCache{},
		CacheTTL:    300 * time.Second,
		CacheSecret: []byte("test-secret"),
	})

	response, err := service.Quote(context.Background(), "corretora-a", validRequest())
	if err != nil {
		t.Fatalf("Quote with unavailable cache: %v", err)
	}
	if response.Source != "live" || response.Degraded {
		t.Fatalf("unexpected response after cache failure: %+v", response)
	}
	if len(quoter.calls) != len(threePartners) {
		t.Fatalf("queried %d partners, want %d after cache failure", len(quoter.calls), len(threePartners))
	}
}

func TestBrokerGoesInThePartnerRequest(t *testing.T) {
	quoter := &fakeQuoter{premiums: defaultPremiums()}
	service := NewService(threePartners[:1], quoter)

	if _, err := service.Quote(context.Background(), "corretora-a", validRequest()); err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if _, err := service.Quote(context.Background(), "corretora-b", validRequest()); err != nil {
		t.Fatalf("Quote: %v", err)
	}

	toA, toB := serialize(t, quoter.requests[0]), serialize(t, quoter.requests[1])
	if toA == toB {
		t.Fatalf("different brokers produced the same request to the partner: %s", toA)
	}

	var body map[string]any
	if err := json.Unmarshal([]byte(toA), &body); err != nil {
		t.Fatalf("request to the partner is not JSON: %v", err)
	}
	if body["broker"] != "corretora-a" {
		t.Errorf("broker %v, expected corretora-a", body["broker"])
	}
	if _, ok := body["vehicle"]; !ok {
		t.Errorf("request to the partner does not carry the vehicle: %s", toA)
	}
}

func serialize(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

func TestNoPartnerQuotesReturnsPartnerFailure(t *testing.T) {
	quoter := &fakeQuoter{premiums: defaultPremiums(), failOn: "partner-slow"}
	_, err := NewService(threePartners[:1], quoter).Quote(
		context.Background(), "corretora-a", validRequest())
	var failure *partner.Error
	if !errors.As(err, &failure) || failure.Partner != "partner-slow" {
		t.Fatalf("error %v does not identify the failed partner", err)
	}
}

func TestEffectiveCacheTTLDoesNotExceedPartnerValidity(t *testing.T) {
	service := NewService(threePartners, &fakeQuoter{}, Dependencies{CacheTTL: 300 * time.Second})
	ttl := service.effectiveTTL([]partner.Quote{
		{ValidForSeconds: 300},
		{ValidForSeconds: 90},
	})
	if ttl != 90*time.Second {
		t.Errorf("effective TTL %s, want 90s", ttl)
	}
	if service.effectiveTTL([]partner.Quote{{ValidForSeconds: 0}}) != 0 {
		t.Error("quote without a positive validity was cacheable")
	}
}

func TestCachedResponseContainsNoRequestPII(t *testing.T) {
	cacheStore := &memoryQuoteCache{}
	service := NewService(threePartners[:1], &fakeQuoter{premiums: defaultPremiums()}, Dependencies{
		Cache:       cacheStore,
		CacheTTL:    300 * time.Second,
		CacheSecret: []byte("test-secret"),
	})
	if _, err := service.Quote(context.Background(), "corretora-a", validRequest()); err != nil {
		t.Fatalf("Quote: %v", err)
	}
	encoded, err := json.Marshal(cacheStore.values)
	if err != nil {
		t.Fatalf("marshal cache values: %v", err)
	}
	for _, privateValue := range []string{"12345678901", "ABC1D23"} {
		if strings.Contains(string(encoded), privateValue) {
			t.Errorf("cache entry contains private value %q", privateValue)
		}
	}
}
