package observability

import (
	"context"
	"fmt"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/resilience"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type Metrics struct {
	breakerState       metric.Int64Gauge
	breakerTransitions metric.Int64Counter
	cacheRequests      metric.Int64Counter
}

func NewMetrics(provider metric.MeterProvider) (*Metrics, error) {
	meter := provider.Meter("quotation-api/business")
	breakerState, err := meter.Int64Gauge(
		"quotation_breaker_state",
		metric.WithDescription("Current partner circuit-breaker state: 0=closed, 1=open, 2=half_open"),
	)
	if err != nil {
		return nil, fmt.Errorf("create breaker state metric: %w", err)
	}
	breakerTransitions, err := meter.Int64Counter(
		"quotation_breaker_transitions",
		metric.WithDescription("Partner circuit-breaker state transitions"),
	)
	if err != nil {
		return nil, fmt.Errorf("create breaker transition metric: %w", err)
	}
	cacheRequests, err := meter.Int64Counter(
		"quotation_cache_requests",
		metric.WithDescription("Quotation cache lookups by outcome"),
	)
	if err != nil {
		return nil, fmt.Errorf("create cache request metric: %w", err)
	}
	return &Metrics{
		breakerState:       breakerState,
		breakerTransitions: breakerTransitions,
		cacheRequests:      cacheRequests,
	}, nil
}

func (m *Metrics) RecordBreakerState(partnerName string, state resilience.State) {
	m.breakerState.Record(context.Background(), int64(state),
		metric.WithAttributes(attribute.String("partner", partnerName)))
}

func (m *Metrics) RecordBreakerTransition(partnerName string, from, to resilience.State) {
	m.breakerTransitions.Add(context.Background(), 1,
		metric.WithAttributes(
			attribute.String("partner", partnerName),
			attribute.String("from", from.String()),
			attribute.String("to", to.String()),
		))
}

func (m *Metrics) RecordCacheRequest(result string) {
	m.cacheRequests.Add(context.Background(), 1,
		metric.WithAttributes(attribute.String("result", result)))
}
