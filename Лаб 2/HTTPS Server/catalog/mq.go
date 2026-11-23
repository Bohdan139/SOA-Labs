package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	exchangeName = "images"
	queueName    = "catalog.image-events"
)

// Повідомлення від Storage до Catalog (routing key image.uploaded).
type imageUploaded struct {
	ID          string `json:"id"` // необов'язково: id, під яким Storage знає файл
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

// StartConsumer підписується на події Storage й оновлює каталог.
func (m *Messaging) StartConsumer(ctx context.Context, store *Store) error {
	ch, err := m.conn.Channel()
	if err != nil {
		return err
	}
	q, err := ch.QueueDeclare(queueName, true, false, false, false, nil)
	if err != nil {
		return err
	}
	for _, key := range []string{"image.uploaded", "image.deleted", "catalog.path.check"} {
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
		log.Printf("mq: %s failed, will retry: %v", d.RoutingKey, err)
		time.Sleep(2 * time.Second)
		d.Nack(false, true)
	}
}

func (m *Messaging) processPathCheck(ctx context.Context, store *Store, d amqp.Delivery) error {
	var req pathCheckRequest
	if err := json.Unmarshal(d.Body, &req); err != nil ||
		req.UserID == "" || req.FolderPath == "" ||
		(d.ReplyTo == "" || d.CorrelationId == "") {
		return fmt.Errorf("%w: bad catalog.path.check payload", ErrInvalid)
	}

	allowed, err := store.CheckPathAccess(ctx, req.UserID, req.FolderPath, req.ImageID)
	if err != nil {
		return err
	}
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
		name, ok := cleanName(e.Name)
		if !ok || e.UserID == "" || e.Size < 0 {
			return fmt.Errorf("%w: bad image.uploaded payload", ErrInvalid)
		}
		names, err := folderPathParts(e.UserID, e.FolderPath)
		if err != nil {
			return fmt.Errorf("%w: bad image.uploaded folder_path", ErrInvalid)
		}
		fid, err := store.ResolvePath(ctx, e.UserID, names)
		if err != nil {
			return err
		}
		_, err = store.CreateItem(ctx, e.UserID, fid, NewItem{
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
	}
	return nil
}
