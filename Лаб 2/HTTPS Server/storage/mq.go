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
	conn  *amqp.Connection
	pubCh *amqp.Channel
	mu    sync.Mutex // канал для публікації не потокобезпечний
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
	if err := ch.ExchangeDeclare(exchangeName, "topic", true, false, false, false, nil); err != nil {
		conn.Close()
		return nil, err
	}
	return &Messaging{conn: conn, pubCh: ch}, nil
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

// CheckPath uses request/reply to ask Catalog whether the path belongs to the
// user and, when imageID is set, contains that image.
func (m *Messaging) CheckPath(ctx context.Context, uid, folderPath, imageID string) (bool, error) {
	if m == nil {
		return false, errors.New("rabbitmq is not configured")
	}

	rpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	ch, err := m.conn.Channel()
	if err != nil {
		return false, err
	}
	defer ch.Close()

	q, err := ch.QueueDeclare("", false, true, true, false, nil)
	if err != nil {
		return false, err
	}
	replies, err := ch.Consume(q.Name, "", true, true, false, false, nil)
	if err != nil {
		return false, err
	}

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
			return response.Allowed, nil
		}
	}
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
