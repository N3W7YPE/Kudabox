package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/config"
)

func TestWebDepsWiresAuthAndPhotoDependencies(t *testing.T) {
	pool := &pgxpool.Pool{}
	cfg := config.Config{
		ListenAddr:      ":9090",
		PhotoDir:        "/tmp/opencode/kudabox-test-photos",
		IntegrationMode: config.ModeMock,
		Mock1CURL:       "http://mock-1c:8081",
	}

	deps, err := webDeps(cfg, pool)
	if err != nil {
		t.Fatalf("webDeps() unexpected error: %v", err)
	}
	if deps.ListenAddr != cfg.ListenAddr {
		t.Errorf("ListenAddr = %q, want %q", deps.ListenAddr, cfg.ListenAddr)
	}
	if deps.PhotoDir != cfg.PhotoDir {
		t.Errorf("PhotoDir = %q, want %q", deps.PhotoDir, cfg.PhotoDir)
	}
	if deps.DB != pool {
		t.Errorf("DB = %p, want %p", deps.DB, pool)
	}
	if deps.Exchange == nil {
		t.Fatal("Exchange = nil, want initialized exchange service")
	}
	if deps.CheckReady == nil {
		t.Fatal("CheckReady = nil, want readiness checker")
	}
	// A nil-pool readiness checker must fail closed rather than panic.
	nilPoolDeps, err := webDeps(cfg, nil)
	if err != nil {
		t.Fatalf("webDeps(nil pool) unexpected error: %v", err)
	}
	if err := nilPoolDeps.CheckReady(context.Background()); err == nil {
		t.Fatal("CheckReady() with nil pool error = nil, want error")
	}
}

func TestWebDepsFailClosedOnInvalidExchangeConfig(t *testing.T) {
	pool := &pgxpool.Pool{}
	for _, tc := range []struct {
		name string
		cfg  config.Config
	}{
		{
			name: "missing integration mode",
			cfg:  config.Config{ListenAddr: ":8080"},
		},
		{
			name: "mock mode missing URL",
			cfg:  config.Config{IntegrationMode: config.ModeMock},
		},
		{
			name: "live mode missing credentials",
			cfg: config.Config{
				IntegrationMode: config.ModeLive,
				Legacy1C:        config.Legacy1C{URL: "https://1c.example.invalid/odata/standard.odata"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := webDeps(tc.cfg, pool); err == nil {
				t.Fatalf("webDeps(%s) = nil error, want fail-closed error", tc.name)
			}
		})
	}
}

func TestWebDepsWiresLiveExternalField(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	cfg := config.Config{
		IntegrationMode: config.ModeLive,
		Legacy1C: config.Legacy1C{
			URL:           srv.URL,
			User:          "svc",
			Password:      "secret",
			ExternalField: "RefExternalId",
		},
	}
	deps, err := webDeps(cfg, &pgxpool.Pool{})
	if err != nil {
		t.Fatalf("webDeps(live) unexpected error: %v", err)
	}
	if deps.Exchange == nil {
		t.Fatal("Exchange = nil, want live exchange service")
	}
}
