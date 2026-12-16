package web

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/db"
	"kudabox/internal/exchange"
	"kudabox/internal/leases"
)

func TestT15SmokeScriptEndToEndAndRestartPersistence(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skipf("bash not found on PATH: %v", err)
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skipf("curl not found on PATH: %v", err)
	}

	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}

	pool := startWebTestDBWithSeedPasswords(t)

	binPath := filepath.Join(t.TempDir(), "mock1c")
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/mock1c")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build cmd/mock1c: %v\n%s", err, out)
	}

	mockDataDir := t.TempDir()
	photoDir := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "smoke.state")

	mockURL, stopMock := startMock1C(t, binPath, mockDataDir)
	baseURL, stopApp := startApp(t, pool, mockURL, photoDir)

	runSmokeScript(t, repoRoot, baseURL, mockURL, stateFile)

	// Restart both app and mock-1c against the same DB pool, photoDir, and mockDataDir.
	stopApp()
	stopMock()

	mockURL2, _ := startMock1C(t, binPath, mockDataDir)
	baseURL2, _ := startApp(t, pool, mockURL2, photoDir)

	runSmokeScript(t, repoRoot, baseURL2, mockURL2, stateFile, "--verify-persistence")
}

func startMock1C(t *testing.T, binPath, mockDataDir string) (string, func()) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port for mock1c: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close ephemeral listener: %v", err)
	}

	var outBuf bytes.Buffer
	cmd := exec.Command(binPath)
	cmd.Env = append(os.Environ(),
		"MOCK1C_LISTEN_ADDR="+addr,
		"MOCK1C_DATA_DIR="+mockDataDir,
	)
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf

	if err := cmd.Start(); err != nil {
		t.Fatalf("start mock1c: %v", err)
	}

	var once sync.Once
	stop := func() {
		once.Do(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
	}
	t.Cleanup(stop)

	mockURL := "http://" + addr
	healthURL := mockURL + "/healthz"
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(healthURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return mockURL, stop
			}
			lastErr = fmt.Errorf("unexpected status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(50 * time.Millisecond)
	}

	stop()
	t.Fatalf("mock1c did not become healthy at %s within 10s (lastErr=%v)\noutput:\n%s", healthURL, lastErr, outBuf.String())
	return "", stop
}

func startApp(t *testing.T, pool *pgxpool.Pool, mockURL, photoDir string) (string, func()) {
	t.Helper()

	store := containers.NewStore(pool)
	gw := containers.NewGateway(pool, store)
	exSvc, err := exchange.NewService(pool, exchange.Config{
		Mode:    exchange.ModeMock,
		MockURL: mockURL,
	})
	if err != nil {
		t.Fatalf("init exchange service: %v", err)
	}

	deps := Deps{
		CheckReady: func(ctx context.Context) error {
			return db.Ready(ctx, pool)
		},
		DB:       pool,
		Store:    store,
		Gateway:  gw,
		Leases:   leases.NewStore(pool, gw, store, leases.DefaultTerms()),
		Exchange: exSvc,
		PhotoDir: photoDir,
	}

	ts := httptest.NewServer(withMiddleware(deps, routesMux(deps)))
	var once sync.Once
	stop := func() {
		once.Do(ts.Close)
	}
	t.Cleanup(stop)

	return ts.URL, stop
}

func runSmokeScript(t *testing.T, repoRoot, baseURL, mockURL, stateFile string, extraArgs ...string) {
	t.Helper()

	args := append([]string{"scripts/smoke.sh"}, extraArgs...)
	cmd := exec.Command("bash", args...)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"BASE_URL="+baseURL,
		"MOCK1C_URL="+mockURL,
		"DEMO_PASSWORD="+seedDemoPassword,
		"PERSISTENCE_STATE_FILE="+stateFile,
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("scripts/smoke.sh %v failed: %v\n%s", extraArgs, err, out)
	}
}
