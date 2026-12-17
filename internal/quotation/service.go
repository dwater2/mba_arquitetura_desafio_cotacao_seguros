package quotation

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	quotationcache "github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/cache"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/observability"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/partner"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/platform"
	"go.opentelemetry.io/otel/trace"
)

type Quoter interface {
	Quote(ctx context.Context, p platform.Partner, request any) (partner.Quote, error)
}

type QuoteCache interface {
	Get(ctx context.Context, key string) ([]partner.Quote, bool, error)
	Set(ctx context.Context, key string, quotes []partner.Quote, ttl time.Duration) error
}

type Dependencies struct {
	Cache       QuoteCache
	CacheTTL    time.Duration
	CacheSecret []byte
	Metrics     *observability.Metrics
}

type Service struct {
	partners    []platform.Partner
	quoter      Quoter
	cache       QuoteCache
	cacheTTL    time.Duration
	cacheSecret []byte
	metrics     *observability.Metrics
}

func NewService(partners []platform.Partner, quoter Quoter, dependencies ...Dependencies) *Service {
	service := &Service{partners: partners, quoter: quoter}
	if len(dependencies) > 0 {
		service.cache = dependencies[0].Cache
		service.cacheTTL = dependencies[0].CacheTTL
		service.cacheSecret = append([]byte(nil), dependencies[0].CacheSecret...)
		service.metrics = dependencies[0].Metrics
	}
	return service
}

func (s *Service) Quote(ctx context.Context, tenant string, request Request) (Response, error) {
	start := time.Now()
	if err := request.Normalize(); err != nil {
		return Response{}, fmt.Errorf("normalize quote request: %w", err)
	}
	forPartner := partnerRequest{Broker: tenant, Request: request}

	cacheKey := ""
	if s.cache != nil {
		var err error
		cacheKey, err = quotationcache.Key(tenant, request, s.cacheSecret)
		if err != nil {
			return Response{}, fmt.Errorf("build quotation cache key: %w", err)
		}
		quotes, hit, err := s.cache.Get(ctx, cacheKey)
		switch {
		case err != nil:
			s.recordCache("error")
			log.Printf("quotation: cache read failed; querying partners: %v", err)
		case hit:
			s.recordCache("hit")
			trace.SpanFromContext(ctx).AddEvent("quote.cache.hit")
			return s.response(tenant, quotes, nil, "cache", start), nil
		default:
			s.recordCache("miss")
		}
	}

	quotes := make([]partner.Quote, 0, len(s.partners))
	unavailable := make([]string, 0)
	var firstFailure error
	for _, p := range s.partners {
		quote, err := s.quoter.Quote(ctx, p, forPartner)
		if err != nil {
			unavailable = append(unavailable, p.Name)
			if firstFailure == nil {
				firstFailure = err
			}
			continue
		}
		quotes = append(quotes, quote)
	}

	if len(quotes) == 0 {
		if firstFailure != nil {
			return Response{}, firstFailure
		}
		return Response{}, errors.New("no partner returned a quotation")
	}

	sort.Slice(quotes, func(i, j int) bool {
		return quotes[i].PremiumCents < quotes[j].PremiumCents
	})

	if s.cache != nil && len(unavailable) == 0 {
		if ttl := s.effectiveTTL(quotes); ttl > 0 {
			if err := s.cache.Set(ctx, cacheKey, quotes, ttl); err != nil {
				s.recordCache("error")
				log.Printf("quotation: cache write failed; returning live quotation: %v", err)
			}
		}
	}
	return s.response(tenant, quotes, unavailable, "live", start), nil
}

func (s *Service) response(tenant string, quotes []partner.Quote, unavailable []string, source string, start time.Time) Response {
	sort.Slice(quotes, func(i, j int) bool {
		return quotes[i].PremiumCents < quotes[j].PremiumCents
	})
	return Response{
		TenantID:            tenant,
		Quotes:              quotes,
		ElapsedMs:           time.Since(start).Milliseconds(),
		Source:              source,
		Degraded:            len(unavailable) > 0,
		UnavailablePartners: unavailable,
	}
}

func (s *Service) effectiveTTL(quotes []partner.Quote) time.Duration {
	ttl := s.cacheTTL
	if ttl <= 0 {
		return 0
	}
	for _, quote := range quotes {
		if quote.ValidForSeconds <= 0 {
			return 0
		}
		validity := time.Duration(quote.ValidForSeconds) * time.Second
		if validity < ttl {
			ttl = validity
		}
	}
	return ttl
}

func (s *Service) recordCache(result string) {
	if s.metrics != nil {
		s.metrics.RecordCacheRequest(result)
	}
}
