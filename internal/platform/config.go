package platform

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Port                    string
	Partners                []Partner
	Tenants                 []string
	Telemetry               Telemetry
	PartnerTimeout          time.Duration
	BreakerFailureThreshold int
	BreakerFailureWindow    time.Duration
	BreakerOpenDuration     time.Duration
	RedisAddress            string
	CacheTTL                time.Duration
	CacheKeySecret          string
}

type Partner struct {
	Name    string
	BaseURL string
}

type Telemetry struct {
	ServiceName string
	Endpoint    string
	Enabled     bool
}

const defaultEndpoints = "partner-slow=http://localhost:9001," +
	"partner-flaky=http://localhost:9002," +
	"partner-degrading=http://localhost:9003"

const defaultTenants = "corretora-a,corretora-b"

const defaultCollector = "http://localhost:4317"

const defaultServiceName = "quotation-api"

const (
	defaultPartnerTimeout          = 2 * time.Second
	defaultBreakerFailureThreshold = 3
	defaultBreakerFailureWindow    = 10 * time.Second
	defaultBreakerOpenDuration     = 10 * time.Second
	defaultRedisAddress            = "localhost:6379"
	defaultCacheTTL                = 300 * time.Second
)

func LoadConfig(env func(string) string) (Config, error) {
	cfg := Config{Port: text(env, "PORT", "8080")}

	var err error
	if cfg.Partners, err = parsePartners(text(env, "PARTNER_ENDPOINTS", defaultEndpoints)); err != nil {
		return Config{}, err
	}
	if cfg.Tenants, err = parseTenants(text(env, "TENANTS", defaultTenants)); err != nil {
		return Config{}, err
	}
	if cfg.Telemetry, err = parseTelemetry(env); err != nil {
		return Config{}, err
	}
	if cfg.PartnerTimeout, err = duration(env, "PARTNER_TIMEOUT", defaultPartnerTimeout); err != nil {
		return Config{}, err
	}
	if cfg.BreakerFailureThreshold, err = positiveInt(env, "BREAKER_FAILURE_THRESHOLD", defaultBreakerFailureThreshold); err != nil {
		return Config{}, err
	}
	if cfg.BreakerFailureWindow, err = duration(env, "BREAKER_FAILURE_WINDOW", defaultBreakerFailureWindow); err != nil {
		return Config{}, err
	}
	if cfg.BreakerOpenDuration, err = duration(env, "BREAKER_OPEN_DURATION", defaultBreakerOpenDuration); err != nil {
		return Config{}, err
	}
	if cfg.RedisAddress = strings.TrimSpace(text(env, "REDIS_ADDRESS", defaultRedisAddress)); cfg.RedisAddress == "" {
		return Config{}, fmt.Errorf("REDIS_ADDRESS: must not be empty")
	}
	if cfg.CacheTTL, err = duration(env, "CACHE_TTL", defaultCacheTTL); err != nil {
		return Config{}, err
	}
	cfg.CacheKeySecret = strings.TrimSpace(env("CACHE_KEY_SECRET"))
	if cfg.CacheKeySecret != "" && len([]byte(cfg.CacheKeySecret)) < 32 {
		return Config{}, fmt.Errorf("CACHE_KEY_SECRET: must contain at least 32 bytes")
	}
	return cfg, nil
}

func duration(env func(string) string, name string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(env(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s: expected a positive duration, got %q", name, raw)
	}
	return value, nil
}

func positiveInt(env func(string) string, name string, fallback int) (int, error) {
	raw := strings.TrimSpace(env(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s: expected a positive integer, got %q", name, raw)
	}
	return value, nil
}

func parseTelemetry(env func(string) string) (Telemetry, error) {
	telemetry := Telemetry{
		ServiceName: text(env, "OTEL_SERVICE_NAME", defaultServiceName),
		Endpoint:    strings.TrimSpace(text(env, "OTEL_EXPORTER_OTLP_ENDPOINT", defaultCollector)),
	}

	switch disabled := strings.ToLower(strings.TrimSpace(env("OTEL_SDK_DISABLED"))); disabled {
	case "", "false":
		telemetry.Enabled = true
	case "true":
		return Telemetry{Enabled: false}, nil
	default:
		return Telemetry{}, fmt.Errorf("OTEL_SDK_DISABLED: %q is neither true nor false", disabled)
	}

	if u, err := url.Parse(telemetry.Endpoint); err != nil || u.Scheme == "" || u.Host == "" {
		return Telemetry{}, fmt.Errorf("OTEL_EXPORTER_OTLP_ENDPOINT: %q is not an absolute URL", telemetry.Endpoint)
	}
	return telemetry, nil
}

func parsePartners(raw string) ([]Partner, error) {
	var partners []Partner
	seen := map[string]bool{}

	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}

		name, endpoint, found := strings.Cut(item, "=")
		name, endpoint = strings.TrimSpace(name), strings.TrimSpace(endpoint)
		if !found || name == "" || endpoint == "" {
			return nil, fmt.Errorf("PARTNER_ENDPOINTS: %q is not in the name=url format", item)
		}

		if u, err := url.Parse(endpoint); err != nil || u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("PARTNER_ENDPOINTS: %q is not an absolute URL", endpoint)
		}
		if seen[name] {
			return nil, fmt.Errorf("PARTNER_ENDPOINTS: partner %q is repeated", name)
		}

		seen[name] = true
		partners = append(partners, Partner{Name: name, BaseURL: strings.TrimRight(endpoint, "/")})
	}

	if len(partners) == 0 {
		return nil, fmt.Errorf("PARTNER_ENDPOINTS: at least one partner is required")
	}
	return partners, nil
}

func parseTenants(raw string) ([]string, error) {
	var tenants []string
	for _, t := range strings.Split(raw, ",") {
		if t = strings.TrimSpace(t); t != "" {
			tenants = append(tenants, t)
		}
	}
	if len(tenants) == 0 {
		return nil, fmt.Errorf("TENANTS: at least one broker is required")
	}
	return tenants, nil
}

func Environment() func(string) string { return os.Getenv }

func text(env func(string) string, key, fallback string) string {
	if v := env(key); v != "" {
		return v
	}
	return fallback
}
