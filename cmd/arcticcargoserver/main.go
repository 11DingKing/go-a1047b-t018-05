// Command arcticcargoserver runs the Arctic-express temperature-controlled cargo
// compartment management backend. It wires the file-backed store, clock, service,
// background worker and HTTP transport together and listens on :51551.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"arcticcargoserver/internal/clock"
	"arcticcargoserver/internal/service"
	"arcticcargoserver/internal/store"
	"arcticcargoserver/internal/transport"
	"arcticcargoserver/internal/worker"
)

type config struct {
	ListenAddr          string `json:"listen_addr"`
	StatePath           string `json:"state_path"`
	WorkerPeriodSeconds int    `json:"worker_period_seconds"`
}

func loadConfig(path string) (config, error) {
	cfg := config{ListenAddr: ":51551", StatePath: "state.json", WorkerPeriodSeconds: 60}
	buf, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(buf, &cfg); err != nil {
		return cfg, err
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":51551"
	}
	if cfg.StatePath == "" {
		cfg.StatePath = "state.json"
	}
	if cfg.WorkerPeriodSeconds <= 0 {
		cfg.WorkerPeriodSeconds = 60
	}
	return cfg, nil
}

func main() {
	configPath := flag.String("config", "config.json", "path to config file")
	flag.Parse()
	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if v := os.Getenv("ARCTIC_LISTEN"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("ARCTIC_STATE"); v != "" {
		cfg.StatePath = v
	}

	st := store.New(cfg.StatePath)
	if err := st.Load(); err != nil {
		log.Printf("warning: state load: %v", err)
	} else {
		log.Printf("state loaded from %s", cfg.StatePath)
	}

	clk := clock.Real{}
	svc := service.New(st, clk)
	wrk := worker.New(svc, clk, time.Duration(cfg.WorkerPeriodSeconds)*time.Second)
	wrk.Start()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           transport.New(svc, wrk),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Printf("shutdown signal received")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		wrk.Stop()
		_ = srv.Shutdown(ctx)
	}()

	log.Printf("arctic cargo server listening on %s", cfg.ListenAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("server: %v", err)
	}
	log.Printf("server stopped")
}
