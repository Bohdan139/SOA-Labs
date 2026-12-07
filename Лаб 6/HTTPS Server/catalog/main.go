package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

func main() {
	password := os.Getenv("NEO4J_PASSWORD")
	if password == "" {
		log.Fatal("NEO4J_PASSWORD is required")
	}
	addr := getenv("ADDR", ":8080")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownTracing, err := initObservability(ctx, "catalog")
	if err != nil {
		log.Printf("otel tracing unavailable: %v", err)
	} else {
		defer shutdownTracing(context.Background())
	}

	store, err := connectStore(ctx, password)
	if err != nil {
		log.Fatalf("neo4j: %v", err)
	}
	defer store.Close(context.Background())

	var mq *Messaging
	if url := os.Getenv("RABBITMQ_URL"); url != "" {
		mq, err = connectMQ(ctx, url)
		if err != nil {
			log.Fatalf("rabbitmq: %v", err)
		}
		defer mq.Close()
		if err := mq.StartConsumer(ctx, store); err != nil {
			log.Fatalf("rabbitmq consumer: %v", err)
		}
		go runCatalogOutboxRelay(ctx, mq, store)
	} else {
		log.Println("RABBITMQ_URL is not set: messaging disabled")
	}

	srv := &Server{
		store:     store,
		mq:        mq,
		verifyURL: os.Getenv("IAM_VERIFY_URL"),
		// куди клієнт іде за байтами зображення (шлях через gateway або повна адреса Storage)
		storageURL: strings.TrimRight(getenv("STORAGE_URL", "http://storage.localhost"), "/"),
		client:     &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport), Timeout: 5 * time.Second},
	}
	if srv.verifyURL == "" {
		log.Println("IAM_VERIFY_URL is not set: trusting X-User-ID header (run behind a gateway only)")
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

	log.Printf("Catalog listening on %s", addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// connectStore чекає, поки Neo4j стане доступним (він стартує повільно).
func runCatalogOutboxRelay(ctx context.Context, mq *Messaging, store *Store) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			items, err := store.ReadyOutbox(ctx, 20)
			if err != nil {
				log.Printf("catalog outbox relay: %v", err)
				continue
			}
			outboxPending.Set(float64(len(items)))
			for _, item := range items {
				err = mq.PublishConfirmed(ctx, item.RoutingKey, item.Payload, item.ID, item.SagaID)
				if err == nil {
					if err := store.PublishOutboxSuccess(ctx, item.ID); err != nil {
						log.Printf("catalog outbox mark: %v", err)
					}
					log.Printf("catalog outbox: published saga_id=%s message_id=%s routing_key=%s", item.SagaID, item.ID, item.RoutingKey)
				} else {
					delay := time.Duration(1<<min(item.Attempts, 6)) * time.Second
					_ = store.PublishOutboxFailed(ctx, item.ID, delay)
					log.Printf("catalog outbox: publish failed saga_id=%s message_id=%s: %v", item.SagaID, item.ID, err)
				}
			}
		}
	}
}

func connectStore(ctx context.Context, password string) (*Store, error) {
	uri := getenv("NEO4J_URI", "bolt://localhost:7687")
	user := getenv("NEO4J_USER", "neo4j")
	database := getenv("NEO4J_DATABASE", "neo4j")

	var lastErr error
	for i := 1; i <= 20; i++ {
		store, err := NewStore(ctx, uri, user, password, database)
		if err == nil {
			return store, nil
		}
		lastErr = err
		log.Printf("neo4j not ready (%d/20): %v", i, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return nil, lastErr
}

func connectMQ(ctx context.Context, url string) (*Messaging, error) {
	var lastErr error
	for i := 1; i <= 10; i++ {
		mq, err := NewMessaging(url)
		if err == nil {
			return mq, nil
		}
		lastErr = err
		log.Printf("rabbitmq not ready (%d/10): %v", i, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return nil, lastErr
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
