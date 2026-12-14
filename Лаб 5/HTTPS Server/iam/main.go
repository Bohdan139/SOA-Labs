package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	timeout, err := time.ParseDuration(env("OIDC_TIMEOUT", "5s"))
	if err != nil || timeout <= 0 {
		log.Fatal("OIDC_TIMEOUT must be a positive duration")
	}

	verifier, err := NewTokenVerifier(
		ctx,
		requiredEnv("OIDC_JWKS_URL"),
		requiredEnv("OIDC_ISSUER"),
		requiredEnv("OIDC_AUDIENCE"),
		timeout,
	)
	if err != nil {
		log.Fatalf("OIDC verifier: %v", err)
	}

	httpServer := &http.Server{
		Addr:              env("ADDR", ":8080"),
		Handler:           (&Server{verifier: verifier}).routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("IAM OIDC verifier listening on %s", httpServer.Addr)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func requiredEnv(key string) string {
	value := os.Getenv(key)
	if value == "" {
		log.Fatalf("%s is required", key)
	}
	return value
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
