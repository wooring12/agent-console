package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"agent-console/internal/indexer"
	"agent-console/internal/server"
)

func runHealthcheck(listenAddr string) int {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil || port == "" {
		port = "4520"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	url := fmt.Sprintf("http://%s/api/health", net.JoinHostPort(host, port))
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		log.Printf("healthcheck error: %v", err)
		return 1
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		log.Printf("healthcheck status=%d", resp.StatusCode)
		return 1
	}
	return 0
}

func main() {
	cfg := server.ConfigFromEnv()
	listenFlag := flag.String("listen", cfg.ListenAddr, "HTTP listen address")
	healthFlag := flag.Bool("healthcheck", false, "run /api/health probe and exit")
	flag.Parse()

	listenAddr := *listenFlag
	if listenAddr == "" {
		listenAddr = "127.0.0.1:4520"
	}
	cfg.ListenAddr = listenAddr

	if *healthFlag {
		os.Exit(runHealthcheck(listenAddr))
	}

	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL 환경변수 필수")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := server.NewPGPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("DB 풀 생성 실패: %v", err)
	}
	defer pool.Close()

	if err := server.Migrate(ctx, pool, cfg.SQLDir); err != nil {
		log.Fatalf("DB 마이그레이션 실패: %v", err)
	}

	store := server.NewPGStore(pool)
	displayTZ := server.CheckDisplayTZ(ctx, store, cfg.DisplayTZ)

	spendIx := indexer.NewIndexer(pool, 10*time.Second)
	acpIx := indexer.NewAcpIndexer(pool, cfg.ACPXSessionsDir, cfg.ACPHost, 5*time.Second, cfg.ACPXCallersDir)
	orchIx := indexer.NewOrchIndexer(pool, cfg.ClaudeProjectsDir, cfg.ACPXSessionsDir, cfg.ACPXCallersDir, cfg.HermesDBPath, cfg.ACPHost, 5*time.Second)

	srv := server.NewServer(cfg, store, displayTZ, spendIx, acpIx, orchIx)

	if cfg.IndexerEnabled {
		spendIx.Start(ctx)
		acpIx.Start(ctx)
		orchIx.Start(ctx)
	} else {
		log.Printf("INDEXER_ENABLED=0 → 색인 중지 상태로 기동")
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		spendIx.Stop()
		acpIx.Stop()
		orchIx.Stop()
		log.Fatalf("수신 포트 바인딩 실패 (%s): %v", cfg.ListenAddr, err)
	}
	log.Printf("agent-console listening on http://%s (tz=%s indexer=%v)", ln.Addr().String(), displayTZ, cfg.IndexerEnabled)

	httpSrv := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			log.Printf("HTTP 서버 종료 오류: %v", err)
		}
	case <-ctx.Done():
		log.Printf("종료 신호 수신 — 정리 시작")
	}

	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shCtx)
	spendIx.Stop()
	acpIx.Stop()
	orchIx.Stop()
}
