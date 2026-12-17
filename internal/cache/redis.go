package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/partner"
	"github.com/redis/go-redis/v9"
)

type RedisStore struct {
	client *redis.Client
}

func NewRedisStore(address string) (*RedisStore, error) {
	if address == "" {
		return nil, fmt.Errorf("redis address is required")
	}
	return &RedisStore{client: redis.NewClient(&redis.Options{Addr: address})}, nil
}

func (s *RedisStore) Get(ctx context.Context, key string) ([]partner.Quote, bool, error) {
	data, err := s.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read quotation cache: %w", err)
	}

	var quotes []partner.Quote
	if err := json.Unmarshal(data, &quotes); err != nil {
		return nil, false, fmt.Errorf("decode quotation cache entry: %w", err)
	}
	if len(quotes) == 0 {
		return nil, false, fmt.Errorf("quotation cache entry contains no quotes")
	}
	return quotes, true, nil
}

func (s *RedisStore) Set(ctx context.Context, key string, quotes []partner.Quote, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("quotation cache TTL must be positive")
	}
	data, err := json.Marshal(quotes)
	if err != nil {
		return fmt.Errorf("encode quotation cache entry: %w", err)
	}
	if err := s.client.Set(ctx, key, data, ttl).Err(); err != nil {
		return fmt.Errorf("write quotation cache: %w", err)
	}
	return nil
}

func (s *RedisStore) Close() error {
	return s.client.Close()
}
