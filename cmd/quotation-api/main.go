package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/cache"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/observability"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/partner"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/platform"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/quotation"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/resilience"
	"go.opentelemetry.io/otel"
)

func main() {
	cfg, err := platform.LoadConfig(platform.Environment())
	if err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}

	ctx, stopListening := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopListening()

	stopTelemetry, err := platform.StartTelemetry(context.Background(), cfg.Telemetry)
	if err != nil {
		log.Fatalf("telemetry: %v", err)
	}

	metrics, err := observability.NewMetrics(otel.GetMeterProvider())
	if err != nil {
		log.Fatalf("business metrics: %v", err)
	}
	redisStore, err := cache.NewRedisStore(cfg.RedisAddress)
	if err != nil {
		log.Fatalf("redis configuration: %v", err)
	}
	cacheKeySecret := []byte(cfg.CacheKeySecret)
	if len(cacheKeySecret) == 0 {
		cacheKeySecret = make([]byte, 32)
		if _, err := rand.Read(cacheKeySecret); err != nil {
			log.Fatalf("generate ephemeral cache key secret: %v", err)
		}
		log.Print("quotation-api: CACHE_KEY_SECRET is unset; using an ephemeral process key")
	}
	breakerOptions := resilience.Options{
		FailureThreshold: cfg.BreakerFailureThreshold,
		FailureWindow:    cfg.BreakerFailureWindow,
		OpenDuration:     cfg.BreakerOpenDuration,
	}
	partnerClient, err := partner.NewClient(cfg.PartnerTimeout, breakerOptions,
		func(name string, from, to resilience.State) {
			metrics.RecordBreakerState(name, to)
			if from != to {
				metrics.RecordBreakerTransition(name, from, to)
			}
		})
	if err != nil {
		log.Fatalf("partner client: %v", err)
	}

	api := quotation.NewAPI(
		quotation.NewService(cfg.Partners, partnerClient, quotation.Dependencies{
			Cache:       redisStore,
			CacheTTL:    cfg.CacheTTL,
			CacheSecret: cacheKeySecret,
			Metrics:     metrics,
		}),
		cfg.Tenants,
	)

	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           platform.InstrumentHandler(api.Routes(), cfg.Telemetry.ServiceName),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		<-ctx.Done()
		log.Print("quotation-api: signal received, shutting down")
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			log.Printf("quotation-api: forced shutdown: %v", err)
		}
		if err := redisStore.Close(); err != nil {
			log.Printf("quotation-api: Redis shutdown: %v", err)
		}
		if err := stopTelemetry(shutdown); err != nil {
			log.Printf("quotation-api: telemetry shutdown: %v", err)
		}
	}()

	log.Printf("quotation-api listening on %s | partners=%d brokers=%v",
		server.Addr, len(cfg.Partners), cfg.Tenants)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server stopped: %v", err)
	}
}
