package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// newID генерує UUID v4 (ідентифікатор зображення, спільний зі сховищем і каталогом).
func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

func main() {
	// Допоміжна команда: storage genkey (друкує новий ключ шифрування)
	if len(os.Args) == 2 && os.Args[1] == "genkey" {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			log.Fatal(err)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(key))
		return
	}

	cipher, err := NewCipher(os.Getenv("ENCRYPTION_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	maxMB, err := strconv.Atoi(getenv("MAX_UPLOAD_MB", "10"))
	if err != nil || maxMB < 1 {
		log.Fatal("MAX_UPLOAD_MB must be a positive integer")
	}
	addr := getenv("ADDR", ":8080")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownTracing, err := initObservability(ctx, "storage")
	if err != nil {
		log.Printf("otel tracing unavailable: %v", err)
	} else {
		defer shutdownTracing(context.Background())
	}

	blobs, err := connectS3(ctx)
	if err != nil {
		log.Fatalf("s3: %v", err)
	}
	log.Printf("storage: s3 bucket %q at %s", getenv("S3_BUCKET", "images"), getenv("S3_ENDPOINT", "minio:9000"))

	var store *Store
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	store, err = connectStore(ctx, databaseURL)
	if err != nil {
		log.Fatalf("postgres: %v", err)
	}
	defer store.Close()

	sagaTimeout, err := time.ParseDuration(getenv("SAGA_TIMEOUT", "2m"))
	if err != nil {
		log.Fatal("SAGA_TIMEOUT must be a valid duration")
	}
	watcherInterval, err := time.ParseDuration(getenv("SAGA_WATCHER_INTERVAL", "5s"))
	if err != nil {
		log.Fatal("SAGA_WATCHER_INTERVAL must be a valid duration")
	}

	var mq *Messaging
	if url := os.Getenv("RABBITMQ_URL"); url != "" {
		mq, err = connectMQ(ctx, url)
		if err != nil {
			log.Fatalf("rabbitmq: %v", err)
		}
		defer mq.Close()
		if err := mq.StartConsumer(ctx, blobs); err != nil {
			log.Fatalf("rabbitmq consumer: %v", err)
		}
		if err := mq.StartSagaConsumer(ctx, store, blobs); err != nil {
			log.Fatalf("rabbitmq saga consumer: %v", err)
		}
		go runOutboxRelay(ctx, mq, store)
		go runSagaWatcher(ctx, store, blobs, watcherInterval)
	} else {
		log.Println("RABBITMQ_URL is not set: messaging disabled, Catalog will not be notified")
	}

	srv := &Server{
		blobs:       blobs,
		cipher:      cipher,
		mq:          mq,
		store:       store,
		verifyURL:   os.Getenv("IAM_VERIFY_URL"),
		client:      &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport), Timeout: 5 * time.Second},
		maxUpload:   int64(maxMB) << 20,
		sagaTimeout: sagaTimeout,
	}
	if srv.verifyURL == "" {
		log.Println("IAM_VERIFY_URL is not set: trusting X-User-ID header (run behind a gateway only)")
	}

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("Storage listening on %s (max upload %d MB)", addr, maxMB)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func connectStore(ctx context.Context, databaseURL string) (*Store, error) {
	store, err := NewStore(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	return store, nil
}

func runOutboxRelay(ctx context.Context, mq *Messaging, store *Store) {
	poll, _ := time.ParseDuration(getenv("OUTBOX_POLL_INTERVAL", "1s"))
	if poll <= 0 {
		poll = time.Second
	}
	batch, _ := strconv.Atoi(getenv("OUTBOX_BATCH_SIZE", "20"))
	if batch < 1 {
		batch = 20
	}
	maxAttempts, _ := strconv.Atoi(getenv("OUTBOX_MAX_ATTEMPTS", "20"))
	if maxAttempts < 1 {
		maxAttempts = 20
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			items, err := store.ReadyOutbox(ctx, batch)
			if err != nil {
				log.Printf("outbox relay: %v", err)
				continue
			}
			outboxPending.Set(float64(len(items)))
			for _, item := range items {
				if item.Attempts >= maxAttempts {
					continue
				}
				var body map[string]any
				if err := json.Unmarshal(item.Payload, &body); err != nil {
					continue
				}
				body["message_id"] = item.ID
				body["saga_id"] = item.SagaID
				payload, err := json.Marshal(body)
				if err != nil {
					continue
				}
				err = mq.PublishConfirmed(ctx, item.RoutingKey, payload, item.ID, item.SagaID)
				if err == nil {
					if err := store.MarkPublished(ctx, item.ID); err != nil {
						log.Printf("outbox publish mark: %v", err)
					}
					log.Printf("outbox: published saga_id=%s message_id=%s routing_key=%s", item.SagaID, item.ID, item.RoutingKey)
					continue
				}
				delay := time.Duration(1<<min(item.Attempts, 6)) * time.Second
				if err := store.MarkOutboxFailed(ctx, item.ID, item.Attempts, delay); err != nil {
					log.Printf("outbox failure update: %v", err)
				}
				log.Printf("outbox: publish failed saga_id=%s message_id=%s attempts=%d: %v", item.SagaID, item.ID, item.Attempts+1, err)
			}
		}
	}
}

func runSagaWatcher(ctx context.Context, store *Store, blobs BlobStore, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sagas, err := store.ExpiredSagas(ctx, 20)
			if err != nil {
				log.Printf("saga watcher: %v", err)
				continue
			}
			for _, s := range sagas {
				claimed, _, err := claimAndReturn(ctx, store, blobs, s)
				if err != nil {
					log.Printf("saga compensate %s: %v", s.SagaID, err)
					continue
				}
				if claimed {
					log.Printf("saga: compensating timeout saga_id=%s", s.SagaID)
					sagaEvents.WithLabelValues("storage", "compensated").Inc()
				}
			}
		}
	}
}

func claimAndReturn(ctx context.Context, store *Store, blobs BlobStore, saga Saga) (bool, Saga, error) {
	x, claimed, err := store.StartCompensation(ctx, saga.SagaID, "saga timeout")
	if err != nil || !claimed {
		return claimed, x, err
	}
	return true, x, compensateSaga(ctx, store, blobs, x)
}

func connectS3(ctx context.Context) (*S3Store, error) {
	accessKey, secretKey := os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY")
	if accessKey == "" || secretKey == "" {
		return nil, errors.New("S3_ACCESS_KEY and S3_SECRET_KEY are required")
	}
	var lastErr error
	for i := 1; i <= 15; i++ {
		store, err := NewS3Store(ctx,
			getenv("S3_ENDPOINT", "minio:9000"),
			accessKey,
			secretKey,
			getenv("S3_BUCKET", "images"),
			getenv("S3_USE_SSL", "false") == "true")
		if err == nil {
			return store, nil
		}
		lastErr = err
		log.Printf("s3 not ready (%d/15): %v", i, err)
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
