package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	exchangeName = "images"
	queueName    = "storage.catalog-events"
)

var ErrInvalid = errors.New("invalid message")

// Storage → Catalog (routing key image.uploaded).
type imageUploaded struct {
	ID          string `json:"id"`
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

// Storage → Catalog (routing key image.deleted).
type imageDeleted struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
}

// Catalog → Storage (routing key catalog.items.removed).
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

// PublishConfirmed публікує outbox-повідомлення і чекає підтвердження брокера.
func (m *Messaging) PublishConfirmed(ctx context.Context, key string, body []byte, messageID, sagaID string) error {
	return m.publishConfirmed(ctx, exchangeName, key, amqp.Publishing{
		ContentType: "application/json", DeliveryMode: amqp.Persistent,
		MessageId: messageID, CorrelationId: sagaID, Body: body,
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

// CheckPath uses request/reply to ask Catalog whether the path belongs to the
// user and, when imageID is set, contains that image.
func (m *Messaging) CheckPath(ctx context.Context, uid, folderPath, imageID string) (bool, error) {
	if m == nil {
		return false, errors.New("rabbitmq is not configured")
	}
	log.Printf("mq: path check start user_id=%s folder_path=%s image_id=%s", uid, folderPath, imageID)
	rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	ch, err := m.conn.Channel()
	if err != nil {
		return false, err
	}
	defer ch.Close()
	log.Printf("mq: path check reply channel opened")

	q, err := ch.QueueDeclare("", false, true, true, false, nil)
	if err != nil {
		return false, err
	}
	log.Printf("mq: path check reply queue declared")
	replies, err := ch.Consume(q.Name, "", true, true, false, false, nil)
	if err != nil {
		return false, err
	}
	log.Printf("mq: path check reply consumer ready")

	correlationID, err := newID()
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(pathCheckRequest{
		UserID: uid, FolderPath: folderPath, ImageID: imageID,
	})
	if err != nil {
		return false, err
	}

	log.Printf("mq: path check publishing correlation_id=%s", correlationID)
	m.mu.Lock()
	err = m.pubCh.PublishWithContext(rpcCtx, exchangeName, "catalog.path.check", false, false, amqp.Publishing{
		ContentType:   "application/json",
		DeliveryMode:  amqp.Persistent,
		ReplyTo:       q.Name,
		CorrelationId: correlationID,
		Body:          body,
	})
	m.mu.Unlock()
	if err != nil {
		return false, err
	}
	log.Printf("mq: path check request published correlation_id=%s", correlationID)

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-rpcCtx.Done():
			return false, fmt.Errorf("catalog path check: %w", rpcCtx.Err())
		case <-timer.C:
			return false, errors.New("catalog path check timed out")
		case d, ok := <-replies:
			if !ok {
				return false, errors.New("catalog reply channel closed")
			}
			if d.CorrelationId != correlationID {
				continue
			}
			var response pathCheckResponse
			if err := json.Unmarshal(d.Body, &response); err != nil {
				return false, fmt.Errorf("decode catalog path check response: %w", err)
			}
			log.Printf("mq: path check response correlation_id=%s allowed=%v", correlationID, response.Allowed)
			return response.Allowed, nil
		}
	}
}

// StartSagaConsumer обробляє підтвердження Catalog і DLQ подій завантаження.
func (m *Messaging) StartSagaConsumer(ctx context.Context, store *Store, blobs BlobStore) error {
	ch, err := m.conn.Channel()
	if err != nil {
		return err
	}
	if err := ch.ExchangeDeclare("images.dlx", "topic", true, false, false, false, nil); err != nil {
		return err
	}
	q, err := ch.QueueDeclare("storage.saga-events", true, false, false, false, nil)
	if err != nil {
		return err
	}
	for _, key := range []string{"image.registered"} {
		if err := ch.QueueBind(q.Name, key, exchangeName, false, nil); err != nil {
			return err
		}
	}
	if err := ch.QueueBind(q.Name, "image.uploaded", "images.dlx", false, nil); err != nil {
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
					return
				}
				var sagaID, messageID string
				if d.CorrelationId != "" {
					sagaID = d.CorrelationId
				}
				if d.MessageId != "" {
					messageID = d.MessageId
				}
				var body map[string]any
				if json.Unmarshal(d.Body, &body) == nil {
					if v, ok := body["saga_id"].(string); ok {
						sagaID = v
					}
					if v, ok := body["message_id"].(string); ok {
						messageID = v
					}
				}
				if messageID == "" {
					messageID = d.MessageId
				}
				if d.RoutingKey == "image.registered" && sagaID != "" {
					ok, err := store.CompleteSaga(ctx, sagaID, messageID)
					if err != nil {
						d.Nack(false, true)
						continue
					}
					log.Printf("mq: saga %s completed=%v message_id=%s", sagaID, ok, messageID)
					d.Ack(false)
					continue
				}
				if d.Exchange == "images.dlx" {
					if sagaID == "" {
						d.Nack(false, false)
						continue
					}
					saga, claimed, err := store.StartCompensation(ctx, sagaID, "catalog upload event reached DLQ or failed")
					if err != nil {
						d.Nack(false, true)
						continue
					}
					if claimed {
						log.Printf("mq: compensating saga %s", saga.SagaID)
						if err := compensateSaga(ctx, store, blobs, saga); err != nil {
							d.Nack(false, true)
							continue
						}
					}
					d.Ack(false)
				} else {
					d.Ack(false)
				}
			}
		}
	}()
	return nil
}

// StartConsumer слухає події Catalog і видаляє файли, які більше не потрібні.
func (m *Messaging) StartConsumer(ctx context.Context, blobs BlobStore) error {
	ch, err := m.conn.Channel()
	if err != nil {
		return err
	}
	q, err := ch.QueueDeclare(queueName, true, false, false, false, nil)
	if err != nil {
		return err
	}
	if err := ch.QueueBind(q.Name, "catalog.items.removed", exchangeName, false, nil); err != nil {
		return err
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
				m.handle(ctx, blobs, d)
			}
		}
	}()
	log.Printf("mq: consuming %s", queueName)
	return nil
}

func (m *Messaging) handle(ctx context.Context, blobs BlobStore, d amqp.Delivery) {
	err := process(ctx, blobs, d)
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
}

func compensateSaga(ctx context.Context, store *Store, blobs BlobStore, saga Saga) error {
	if err := blobs.Delete(ctx, saga.StorageKey); err != nil && !errors.Is(err, ErrBlobNotFound) {
		return err
	}
	return store.FinishCompensation(ctx, saga.SagaID, "image.upload.compensated", map[string]any{
		"saga_id":     saga.SagaID,
		"image_id":    saga.ImageID,
		"user_id":     saga.UserID,
		"storage_key": saga.StorageKey,
	})
}

func process(ctx context.Context, blobs BlobStore, d amqp.Delivery) error {
	if d.RoutingKey != "catalog.items.removed" {
		return nil
	}
	var e itemsRemoved
	if err := json.Unmarshal(d.Body, &e); err != nil || !uidPattern.MatchString(e.UserID) {
		return fmt.Errorf("%w: bad catalog.items.removed payload", ErrInvalid)
	}
	for _, key := range e.StorageKeys {
		// видаляємо лише файли цього користувача, створені Storage (ключ вигляду <user_id>/<uuid>)
		id, ok := strings.CutPrefix(key, e.UserID+"/")
		if !ok || !idPattern.MatchString(id) {
			log.Printf("mq: skipping foreign storage key %q", key)
			continue
		}
		if err := blobs.Delete(ctx, key); err != nil {
			return err
		}
	}
	return nil
}
