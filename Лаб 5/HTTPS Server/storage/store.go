package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

type Saga struct {
	SagaID     string    `json:"saga_id"`
	ImageID    string    `json:"image_id"`
	UserID     string    `json:"user_id"`
	StorageKey string    `json:"storage_key"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason,omitempty"`
	Version    int       `json:"version"`
	DeadlineAt time.Time `json:"deadline_at"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Outbox struct {
	ID            string
	SagaID        string
	RoutingKey    string
	Payload       []byte
	Status        string
	Attempts      int
	NextAttemptAt time.Time
}

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if _, err := pool.Exec(ctx, schemaSQL); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) CreateSaga(ctx context.Context, sagaID, imageID, userID, storageKey string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO saga_state
 (saga_id,image_id,user_id,storage_key,status,deadline_at) VALUES ($1,$2,$3,$4,'UPLOADING',now())`,
		sagaID, imageID, userID, storageKey)
	return err
}

func (s *Store) ActivateSaga(ctx context.Context, sagaID string, timeout time.Duration, routingKey string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `UPDATE saga_state
 SET status='PENDING', deadline_at=now()+$2::interval, version=version+1, updated_at=now()
 WHERE saga_id=$1 AND status='UPLOADING'`,
		sagaID, fmt.Sprintf("%s", timeout))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("saga is not in UPLOADING state")
	}

	messageID, err := newID()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox
 (id,saga_id,routing_key,payload,status,attempts,next_attempt_at)
 VALUES ($1,$2,$3,$4,'PENDING',0,now())`,
		messageID, sagaID, routingKey, body)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ReadyOutbox(ctx context.Context, limit int) ([]Outbox, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text,saga_id::text,routing_key,payload,status,attempts,next_attempt_at
 FROM outbox WHERE status='PENDING' AND next_attempt_at<=now()
 ORDER BY created_at LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []Outbox
	for rows.Next() {
		var o Outbox
		if err := rows.Scan(&o.ID, &o.SagaID, &o.RoutingKey, &o.Payload, &o.Status, &o.Attempts, &o.NextAttemptAt); err != nil {
			return nil, err
		}
		items = append(items, o)
	}
	return items, rows.Err()
}

func (s *Store) MarkPublished(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE outbox SET status='PUBLISHED',published_at=now() WHERE id=$1 AND status='PENDING'`, id)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("outbox record already published")
	}
	return err
}

func (s *Store) MarkOutboxFailed(ctx context.Context, id string, attempts int, delay time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE outbox SET attempts=$2,next_attempt_at=now()+$3::interval WHERE id=$1`,
		id, attempts+1, fmt.Sprintf("%s", delay))
	return err
}

func (s *Store) CompleteSaga(ctx context.Context, sagaID, messageID string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var exists bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM inbox WHERE message_id=$1)`, messageID).Scan(&exists)
	if err != nil {
		return false, err
	}
	if exists {
		return false, tx.Commit(ctx)
	}
	_, err = tx.Exec(ctx, `INSERT INTO inbox(message_id) VALUES($1)`, messageID)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE saga_state SET status='COMPLETED',version=version+1,updated_at=now()
 WHERE saga_id=$1 AND status='PENDING'`, sagaID)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) GetSaga(ctx context.Context, sagaID, userID string) (Saga, error) {
	var x Saga
	err := s.pool.QueryRow(ctx, `SELECT saga_id::text,image_id,user_id,storage_key,status,COALESCE(reason,''),version,deadline_at,created_at,updated_at
 FROM saga_state WHERE saga_id=$1 AND user_id=$2`, sagaID, userID).Scan(
		&x.SagaID, &x.ImageID, &x.UserID, &x.StorageKey, &x.Status, &x.Reason, &x.Version, &x.DeadlineAt, &x.CreatedAt, &x.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return x, errors.New("saga not found")
	}
	return x, err
}

func (s *Store) ListSagas(ctx context.Context, userID, status string) ([]Saga, error) {
	rows, err := s.pool.Query(ctx, `SELECT saga_id::text,image_id,user_id,storage_key,status,COALESCE(reason,''),version,deadline_at,created_at,updated_at
 FROM saga_state WHERE user_id=$1 AND ($2='' OR status=$2) ORDER BY created_at DESC LIMIT 100`, userID, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Saga
	for rows.Next() {
		var x Saga
		if err := rows.Scan(&x.SagaID, &x.ImageID, &x.UserID, &x.StorageKey, &x.Status, &x.Reason, &x.Version, &x.DeadlineAt, &x.CreatedAt, &x.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) ExpiredSagas(ctx context.Context, limit int) ([]Saga, error) {
	rows, err := s.pool.Query(ctx, `SELECT saga_id::text,image_id,user_id,storage_key,status,COALESCE(reason,''),version,deadline_at,created_at,updated_at
 FROM saga_state WHERE status IN ('PENDING','UPLOADING') AND deadline_at IS NOT NULL AND deadline_at<now()
 ORDER BY deadline_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Saga
	for rows.Next() {
		var x Saga
		if err := rows.Scan(&x.SagaID, &x.ImageID, &x.UserID, &x.StorageKey, &x.Status, &x.Reason, &x.Version, &x.DeadlineAt, &x.CreatedAt, &x.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) StartCompensation(ctx context.Context, sagaID, reason string) (Saga, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Saga{}, false, err
	}
	defer tx.Rollback(ctx)
	var x Saga
	err = tx.QueryRow(ctx, `UPDATE saga_state SET status='COMPENSATING',reason=$2,version=version+1,updated_at=now()
 WHERE saga_id=$1 AND status IN ('PENDING','UPLOADING')
 RETURNING saga_id::text,image_id,user_id,storage_key,status,COALESCE(reason,''),version,deadline_at,created_at,updated_at`,
		sagaID, reason).Scan(&x.SagaID, &x.ImageID, &x.UserID, &x.StorageKey, &x.Status, &x.Reason, &x.Version, &x.DeadlineAt, &x.CreatedAt, &x.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Saga{}, false, tx.Commit(ctx)
	}
	if err != nil {
		return Saga{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Saga{}, false, err
	}
	return x, true, nil
}

func (s *Store) FinishCompensation(ctx context.Context, sagaID, routingKey string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	messageID, err := newID()
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE saga_state SET status='COMPENSATED',version=version+1,updated_at=now()
 WHERE saga_id=$1 AND status='COMPENSATING'`, sagaID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox(id,saga_id,routing_key,payload,status,attempts,next_attempt_at)
 VALUES($1,$2,$3,$4,'PENDING',0,now())`, messageID, sagaID, routingKey, body)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
