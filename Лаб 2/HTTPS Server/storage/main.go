package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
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

	blobs, err := connectS3(ctx)
	if err != nil {
		log.Fatalf("s3: %v", err)
	}
	log.Printf("storage: s3 bucket %q at %s", getenv("S3_BUCKET", "images"), getenv("S3_ENDPOINT", "minio:9000"))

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
	} else {
		log.Println("RABBITMQ_URL is not set: messaging disabled, Catalog will not be notified")
	}

	srv := &Server{
		blobs:     blobs,
		cipher:    cipher,
		mq:        mq,
		verifyURL: os.Getenv("IAM_VERIFY_URL"),
		client:    &http.Client{Timeout: 5 * time.Second},
		maxUpload: int64(maxMB) << 20,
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
