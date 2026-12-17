package cache_test

import (
	"strings"
	"testing"

	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/cache"
	"github.com/GuilhermeOliveira591/mba_arquitetura_desafio_cotacao_seguros/internal/quotation"
)

func TestKeyIncludesTenantAndDoesNotExposeRiskFields(t *testing.T) {
	request := quotation.Request{
		Driver:   quotation.Driver{Document: "12345678901", BirthYear: 1985},
		Vehicle:  quotation.Vehicle{Plate: "ABC1D23", Model: "Onix 1.0", Year: 2020, ValueCents: 7500000},
		Coverage: "comprehensive",
	}
	secret := []byte("test-secret")

	keyA, err := cache.Key("corretora-a", request, secret)
	if err != nil {
		t.Fatalf("Key for tenant A: %v", err)
	}
	keyAAgain, err := cache.Key("corretora-a", request, secret)
	if err != nil {
		t.Fatalf("second Key for tenant A: %v", err)
	}
	keyB, err := cache.Key("corretora-b", request, secret)
	if err != nil {
		t.Fatalf("Key for tenant B: %v", err)
	}

	if keyA != keyAAgain {
		t.Errorf("same tenant and request produced different keys: %q and %q", keyA, keyAAgain)
	}
	if keyA == keyB {
		t.Error("different tenants produced the same cache key")
	}
	for _, privateValue := range []string{"12345678901", "ABC1D23"} {
		if strings.Contains(keyA, privateValue) {
			t.Errorf("cache key exposes private value %q", privateValue)
		}
	}
	if !strings.HasPrefix(keyA, "quote:v1:corretora-a:") {
		t.Errorf("key %q omits tenant or version prefix", keyA)
	}
}

func TestKeyRequiresTenantAndSecret(t *testing.T) {
	cases := map[string]struct {
		tenant string
		secret []byte
	}{
		"missing tenant": {secret: []byte("secret")},
		"missing secret": {tenant: "corretora-a"},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := cache.Key(testCase.tenant, quotation.Request{}, testCase.secret); err == nil {
				t.Fatal("invalid cache key inputs were accepted")
			}
		})
	}
}
