package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/config"
)

func TestWebDepsWiresAuthAndPhotoDependencies(t *testing.T) {
	pool := &pgxpool.Pool{}
	cfg := config.Config{
		ListenAddr: ":9090",
		PhotoDir:   "/tmp/opencode/kudabox-test-photos",
	}

	deps := webDeps(cfg, pool)
	if deps.ListenAddr != cfg.ListenAddr {
		t.Errorf("ListenAddr = %q, want %q", deps.ListenAddr, cfg.ListenAddr)
	}
	if deps.PhotoDir != cfg.PhotoDir {
		t.Errorf("PhotoDir = %q, want %q", deps.PhotoDir, cfg.PhotoDir)
	}
	if deps.DB != pool {
		t.Errorf("DB = %p, want %p", deps.DB, pool)
	}
	if deps.CheckReady == nil {
		t.Fatal("CheckReady = nil, want readiness checker")
	}
	// A nil-pool readiness checker must fail closed rather than panic.
	nilPoolDeps := webDeps(cfg, nil)
	if err := nilPoolDeps.CheckReady(context.Background()); err == nil {
		t.Fatal("CheckReady() with nil pool error = nil, want error")
	}
}
