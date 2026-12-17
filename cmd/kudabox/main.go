// Command kudabox запускает HTTP-сервис Kudabox.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/ai"
	"kudabox/internal/config"
	"kudabox/internal/containers"
	"kudabox/internal/db"
	"kudabox/internal/exchange"
	"kudabox/internal/leases"
	"kudabox/internal/web"
)

const configPath = "config.yaml"

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func webDeps(cfg config.Config, pool *pgxpool.Pool) (web.Deps, error) {
	store := containers.NewStore(pool)
	gw := containers.NewGateway(pool, store)
	exSvc, err := exchange.NewService(pool, exchange.Config{
		Mode:          exchange.Mode(cfg.IntegrationMode),
		MockURL:       cfg.Mock1CURL,
		LiveBaseURL:   cfg.Legacy1C.URL,
		LiveUsername:  cfg.Legacy1C.User,
		LivePassword:  cfg.Legacy1C.Password,
		LiveEntitySet: "Document_СчетНаОплатуПокупателю",
		ExternalField: cfg.Legacy1C.ExternalField,
	})
	if err != nil {
		return web.Deps{}, fmt.Errorf("init exchange service: %w", err)
	}
	aiStore := ai.NewStore(pool)
	aiSvc := ai.NewService(cfg.AI, aiStore)
	var ocrSvc *ai.OCRService
	if cfg.OCR.Mode == config.OCRModeLocal {
		// Local OCR only: provider/model are audit metadata for the in-process
		// tesseract adapter (`tesseract ... -l eng`), not a cloud endpoint.
		ocrSvc = &ai.OCRService{
			Reader: &ai.LocalTesseractReader{
				Path:    cfg.OCR.TesseractPath,
				Timeout: time.Duration(cfg.OCR.TimeoutSeconds) * time.Second,
			},
			Store:    aiStore,
			Mode:     config.OCRModeLocal,
			Provider: "tesseract",
			Model:    "eng",
		}
	}
	return web.Deps{
		ListenAddr: cfg.ListenAddr,
		CheckReady: func(checkCtx context.Context) error {
			return db.Ready(checkCtx, pool)
		},
		DB:       pool,
		Store:    store,
		Gateway:  gw,
		Leases:   leases.NewStore(pool, gw, store, leases.DefaultTerms()),
		Exchange: exSvc,
		AI:       aiSvc,
		OCR:      ocrSvc,
		PhotoDir: cfg.PhotoDir,
	}, nil
}

func run() error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(cfg.DatabaseURL) == "" {
		return errors.New("DATABASE_URL is required")
	}

	if cfg.IntegrationMode == config.ModeMock {
		log.Printf("integration mode: %s (demo stub)", cfg.IntegrationMode)
	} else {
		log.Printf("integration mode: %s", cfg.IntegrationMode)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer pool.Close()

	if err := db.Migrate(pool); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	deps, err := webDeps(cfg, pool)
	if err != nil {
		return err
	}
	srv := web.New(deps)

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve http: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown http: %w", err)
		}
		err := <-errCh
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve http: %w", err)
		}
		return nil
	}
}
