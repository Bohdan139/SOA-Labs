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
)

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	// Допоміжна команда: iam promote user@example.com (робить користувача адміністратором)
	if len(os.Args) == 3 && os.Args[1] == "promote" {
		promote(dbURL, os.Args[2])
		return
	}

	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		log.Fatal("JWT_SECRET must be at least 32 characters")
	}
	addr := getenv("ADDR", ":8080")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownTracing, err := initObservability(ctx, "iam")
	if err != nil {
		log.Printf("otel tracing unavailable: %v", err)
	} else {
		defer shutdownTracing(context.Background())
	}

	store, err := connectWithRetry(ctx, dbURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer store.Close()

	go cleanupLoop(ctx, store)

	srv := &Server{
		store: store,
		tokens: &TokenManager{
			secret:     []byte(secret),
			issuer:     getenv("JWT_ISSUER", "iam"),
			accessTTL:  15 * time.Minute,
			refreshTTL: 30 * 24 * time.Hour,
		},
	}

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("IAM listening on %s", addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// connectWithRetry чекає, поки PostgreSQL стане доступним (корисно при старті в docker-compose).
func connectWithRetry(ctx context.Context, url string) (*Store, error) {
	var lastErr error
	for i := 1; i <= 15; i++ {
		store, err := NewStore(ctx, url)
		if err == nil {
			return store, nil
		}
		lastErr = err
		log.Printf("database not ready (%d/15): %v", i, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return nil, lastErr
}

// cleanupLoop раз на годину видаляє прострочені refresh-токени.
func cleanupLoop(ctx context.Context, store *Store) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := store.DeleteExpiredTokens(ctx)
			if err != nil {
				log.Printf("cleanup: %v", err)
			} else if n > 0 {
				log.Printf("removed %d expired refresh tokens", n)
			}
		}
	}
}

func promote(dbURL, email string) {
	ctx := context.Background()
	store, err := NewStore(ctx, dbURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer store.Close()

	email = strings.ToLower(strings.TrimSpace(email))
	if err := store.SetRole(ctx, email, "admin"); errors.Is(err, ErrNotFound) {
		log.Fatalf("user %s not found", email)
	} else if err != nil {
		log.Fatalf("promote: %v", err)
	}
	fmt.Printf("%s is now admin (log in again to get a new token)\n", email)
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
