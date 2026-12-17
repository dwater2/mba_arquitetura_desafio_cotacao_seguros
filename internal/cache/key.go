package cache

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

func Key(tenant string, normalizedRequest any, secret []byte) (string, error) {
	if tenant == "" {
		return "", fmt.Errorf("cache key tenant is required")
	}
	if len(secret) == 0 {
		return "", fmt.Errorf("cache key secret is required")
	}

	payload, err := json.Marshal(normalizedRequest)
	if err != nil {
		return "", fmt.Errorf("encode normalized request for cache key: %w", err)
	}

	mac := hmac.New(sha256.New, secret)
	if _, err := mac.Write(payload); err != nil {
		return "", fmt.Errorf("hash normalized request for cache key: %w", err)
	}
	return "quote:v1:" + tenant + ":" + hex.EncodeToString(mac.Sum(nil)), nil
}
