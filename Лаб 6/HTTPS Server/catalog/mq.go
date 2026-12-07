package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	exchangeName     = "images"
	queueName        = "catalog.image-events.v2"
	dlxName          = "images.dlx"
	dlqName          = "catalog.image-events.dlq"
	retryQueuePrefix = "catalog.image-events.retry"
)

var retryableRoutingKeys = []string{"image.uploaded", "image.deleted", "image.upload.compensated"}

func retryQueueName(routingKey string) string {
	return retryQueuePrefix + "." + strings.ReplaceAll(routingKey, ".", "-")
}

// Повідомлення від Storage до Catalog (routing key image.uploaded).
type imageUploaded struct {
	ID          string `json:"id"` // необов'язково: id, під яким Storage знає файл
	UserID      string `json:"user_id"`
	FolderPath  string `json:"folder_path"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	StorageKey  string `json:"storage_key"`
	SagaID      string `json:"saga_id,omitempty"`
	MessageID   string `json:"message_id,omitempty"`
}

type pathCheckRequest struct {
	UserID     string `json:"user_id"`
	FolderPath string `json:"folder_path"`
	ImageID    string `json:"image_id,omitempty"`
}

type pathCheckResponse struct {
	Allowed bool `json:"allowed"`
}

// Повідомлення від Storage до Catalog (routing key image.deleted).
type imageDeleted struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
}

// Повідомлення від Catalog до Storage (routing key catalog.items.removed).
type itemsRemoved struct {
	UserID      string   `json:"user_id"`
	StorageKeys []string `json:"storage_keys"`
}

type Messaging struct {
	conn       *amqp.Connection
	pubCh      *amqp.Channel
	confirmCh  *amqp.Channel
	confirms   <-chan amqp.Confirmation
	confirmTag uint64
	mu         sync.Mutex // канал для публікації не потокобезпечний
}

func NewMessaging(url string) (*Messaging, error) {
	conn, err := amqp.Dial(url)
	if err != nil {
		return nil, err
	}
	ch, err := conn.Channel()
	if err != nil {
		conn.Close()
		return nil, err
	}
	confirmCh, err := conn.Channel()
	if err != nil {
		ch.Close()
		conn.Close()
		return nil, err
	}
	if err := confirmCh.Confirm(false); err != nil {
		confirmCh.Close()
		ch.Close()
		conn.Close()
		return nil, err
	}
	confirms := confirmCh.NotifyPublish(make(chan amqp.Confirmation, 16))
	if err := ch.ExchangeDeclare(exchangeName, "topic", true, false, false, false, nil); err != nil {
		conn.Close()
		return nil, err
	}
	if err := ch.ExchangeDeclare(dlxName, "topic", true, false, false, false, nil); err != nil {
		conn.Close()
		return nil, err
	}
	return &Messaging{conn: conn, pubCh: ch, confirmCh: confirmCh, confirms: confirms}, nil
}

func (m *Messaging) Close() {
	if m != nil {
		m.conn.Close()
	}
}

// Publish безпечно викликати на nil: тоді повідомлення просто не надсилається.
func (m *Messaging) Publish(ctx context.Context, key string, v any) error {
	if m == nil {
		return nil
	}
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pubCh.PublishWithContext(ctx, exchangeName, key, false, false, amqp.Publishing{
		ContentType:  "application/json",
		DeliveryMode: amqp.Persistent,
		Body:         body,
	})
}

func (m *Messaging) PublishConfirmed(ctx context.Context, key string, payload map[string]any, messageID, sagaID string) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return m.publishConfirmed(ctx, exchangeName, key, amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent, MessageId: messageID, CorrelationId: sagaID, Body: body,
	})
}

func (m *Messaging) publishConfirmed(ctx context.Context, exchange, key string, message amqp.Publishing) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.confirmCh.PublishWithContext(ctx, exchange, key, false, false, message); err != nil {
		return err
	}
	m.confirmTag++
	expectedTag := m.confirmTag
	for {
		select {
		case confirm, ok := <-m.confirms:
			if !ok {
				return amqp.ErrClosed
			}
			if confirm.DeliveryTag < expectedTag {
				continue
			}
			if confirm.DeliveryTag > expectedTag {
				return fmt.Errorf("unexpected RabbitMQ publish confirmation tag %d (expected %d)", confirm.DeliveryTag, expectedTag)
			}
			if !confirm.Ack {
				return errors.New("rabbitmq did not acknowledge publish")
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// StartConsumer підписується на події Storage й оновлює каталог.
func (m *Messaging) StartConsumer(ctx context.Context, store *Store) error {
	ch, err := m.conn.Channel()
	if err != nil {
		return err
	}
	dlq, err := ch.QueueDeclare(dlqName, true, false, false, false, nil)
	if err != nil {
		return err
	}
	if err := ch.QueueBind(dlq.Name, "#", dlxName, false, nil); err != nil {
		return err
	}
	for _, key := range retryableRoutingKeys {
		if _, err := ch.QueueDeclare(retryQueueName(key), true, false, false, false,
			amqp.Table{
				"x-dead-letter-exchange":    exchangeName,
				"x-dead-letter-routing-key": key,
			}); err != nil {
			return err
		}
	}
	q, err := ch.QueueDeclare(queueName, true, false, false, false,
		map[string]any{"x-dead-letter-exchange": dlxName})
	if err != nil {
		return err
	}
	for _, key := range []string{"image.uploaded", "image.deleted", "image.upload.compensated", "catalog.path.check"} {
		if err := ch.QueueBind(q.Name, key, exchangeName, false, nil); err != nil {
			return err
		}
	}
	if err := ch.Qos(10, 0, false); err != nil {
		return err
	}
	msgs, err := ch.Consume(q.Name, "", false, false, false, false, nil)
	if err != nil {
		return err
	}

	go func() {
		defer ch.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case d, ok := <-msgs:
				if !ok {
					log.Println("mq: consumer channel closed")
					return
				}
				m.handle(ctx, store, d)
			}
		}
	}()
	log.Printf("mq: consuming %s", queueName)
	return nil
}

func (m *Messaging) handle(ctx context.Context, store *Store, d amqp.Delivery) {
	if d.RoutingKey == "catalog.path.check" {
		err := m.processPathCheck(ctx, store, d)
		switch {
		case err == nil:
			d.Ack(false)
		case errors.Is(err, ErrInvalid):
			log.Printf("mq: dropping %s: %v", d.RoutingKey, err)
			d.Nack(false, false)
		default:
			log.Printf("mq: %s failed, will retry: %v", d.RoutingKey, err)
			time.Sleep(2 * time.Second)
			d.Nack(false, true)
		}
		return
	}
	err := process(ctx, store, d)
	switch {
	case err == nil, errors.Is(err, ErrConflict):
		// успішно або дубль (повторна доставка): підтверджуємо
		d.Ack(false)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalid):
		// повторна спроба нічого не змінить: відкидаємо
		log.Printf("mq: dropping %s: %v", d.RoutingKey, err)
		d.Nack(false, false)
	default:
		count := retryCount(d.Headers)
		max, _ := strconv.Atoi(getenv("CONSUMER_MAX_RETRIES", "5"))
		if count >= max {
			log.Printf("mq: dlq %s saga_id=%s message_id=%s: %v", d.RoutingKey, d.CorrelationId, d.MessageId, err)
			sagaEvents.WithLabelValues("catalog", "dlq").Inc()
			d.Nack(false, false)
			return
		}
		delay := time.Duration(1<<min(count, 6)) * time.Second
		log.Printf("mq: retry %s count=%d/%d saga_id=%s message_id=%s: %v", d.RoutingKey, count+1, max, d.CorrelationId, d.MessageId, err)
		if err := m.publishRetry(ctx, d, count+1, delay); err != nil {
			log.Printf("mq: retry publish failed for %s message_id=%s: %v", d.RoutingKey, d.MessageId, err)
			d.Nack(false, true)
			return
		}
		d.Ack(false)
	}
}

func (m *Messaging) publishRetry(ctx context.Context, d amqp.Delivery, retryCount int, delay time.Duration) error {
	headers := make(amqp.Table, len(d.Headers)+1)
	for key, value := range d.Headers {
		headers[key] = value
	}
	headers["x-retry-count"] = retryCount

	publishCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	return m.publishConfirmed(publishCtx, "", retryQueueName(d.RoutingKey), amqp.Publishing{
		ContentType: d.ContentType, ContentEncoding: d.ContentEncoding, DeliveryMode: amqp.Persistent,
		Priority: d.Priority, CorrelationId: d.CorrelationId, ReplyTo: d.ReplyTo,
		Expiration: strconv.FormatInt(delay.Milliseconds(), 10),
		MessageId:  d.MessageId, Timestamp: d.Timestamp, Type: d.Type,
		UserId: d.UserId, AppId: d.AppId, Headers: headers, Body: d.Body,
	})
}

func retryCount(headers amqp.Table) int {
	if headers == nil {
		return 0
	}
	switch v := headers["x-retry-count"].(type) {
	case int:
		return v
	case int32:
		return int(v)
	case int64:
		return int(v)
	default:
		return 0
	}
}

func (m *Messaging) processPathCheck(ctx context.Context, store *Store, d amqp.Delivery) error {
	var req pathCheckRequest
	if err := json.Unmarshal(d.Body, &req); err != nil ||
		req.UserID == "" || req.FolderPath == "" ||
		(d.ReplyTo == "" || d.CorrelationId == "") {
		return fmt.Errorf("%w: bad catalog.path.check payload", ErrInvalid)
	}

	log.Printf("mq: path check received correlation_id=%s user_id=%s folder_path=%s image_id=%s", d.CorrelationId, req.UserID, req.FolderPath, req.ImageID)
	allowed, err := store.CheckPathAccess(ctx, req.UserID, req.FolderPath, req.ImageID)
	if err != nil {
		return err
	}
	log.Printf("mq: path check resolved correlation_id=%s allowed=%v", d.CorrelationId, allowed)
	body, err := json.Marshal(pathCheckResponse{Allowed: allowed})
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pubCh.PublishWithContext(ctx, "", d.ReplyTo, false, false, amqp.Publishing{
		ContentType:   "application/json",
		CorrelationId: d.CorrelationId,
		Body:          body,
	})
}

func process(ctx context.Context, store *Store, d amqp.Delivery) error {
	switch d.RoutingKey {
	case "image.uploaded":
		var e imageUploaded
		if err := json.Unmarshal(d.Body, &e); err != nil {
			return fmt.Errorf("%w: bad json", ErrInvalid)
		}
		mode := getenv("CONSUMER_FAIL_MODE", "off")
		if mode == "always" {
			return errors.New("controlled consumer failure")
		}
		if mode == "random" {
			rate, _ := strconv.ParseFloat(getenv("CONSUMER_FAIL_RATE", "0.5"), 64)
			if rate > 0 && rand.Float64() < rate {
				return errors.New("controlled random consumer failure")
			}
		}
		if mode == "ignore" {
			raw := getenv("SAGA_TIMEOUT", "2m")

			duration, err := time.ParseDuration(raw)
			if err != nil {
				return errors.New("SAGA_TIMEOUT setup with wrong value")
			}
			duration += 30 * time.Second

			time.Sleep(duration)

		}

		name, ok := cleanName(e.Name)
		if !ok || e.UserID == "" || e.Size < 0 {
			return fmt.Errorf("%w: bad image.uploaded payload", ErrInvalid)
		}
		messageID := e.MessageID
		if messageID == "" {
			messageID = d.MessageId
		}
		if messageID == "" {
			messageID = d.RoutingKey + ":" + e.ID
		}
		_, err := store.ProcessUploaded(ctx, messageID, e.SagaID, NewItem{
			ID: e.ID, FolderPath: e.FolderPath, Name: name, ContentType: e.ContentType,
			Size: e.Size, StorageKey: e.StorageKey, UploadedBy: e.UserID,
		})
		return err

	case "image.deleted":
		var e imageDeleted
		if err := json.Unmarshal(d.Body, &e); err != nil || e.ID == "" || e.UserID == "" {
			return fmt.Errorf("%w: bad image.deleted payload", ErrInvalid)
		}
		_, err := store.DeleteItem(ctx, e.UserID, e.ID)
		if errors.Is(err, ErrNotFound) {
			return nil // вже видалено
		}
		return err
	case "image.upload.compensated":
		var e struct {
			ImageID string `json:"image_id"`
			UserID  string `json:"user_id"`
		}
		if err := json.Unmarshal(d.Body, &e); err != nil {
			return fmt.Errorf("%w: bad compensation payload", ErrInvalid)
		}
		if e.ImageID == "" {
			return fmt.Errorf("%w: missing image_id", ErrInvalid)
		}
		_, err := store.DeleteItem(ctx, e.UserID, e.ImageID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	return nil
}
