// Package kafka publishes and consumes accepted view events.
package kafka

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	kafkago "github.com/segmentio/kafka-go"
	"highload-counters/internal/domain"
)

// Event is the wire format of one accepted (already deduplicated) view.
type Event struct {
	PostID   int64 `json:"postId"`
	ViewerID int64 `json:"viewerId"`
	At       int64 `json:"at"` // unix ms, for lag measurement
}

type Producer struct{ w *kafkago.Writer }

// NewProducer keys messages by post id: all views of a post land in one
// partition, so consumers never update the same counter row concurrently.
func NewProducer(brokers, topic string) *Producer {
	return &Producer{w: &kafkago.Writer{
		Addr:         kafkago.TCP(strings.Split(brokers, ",")...),
		Topic:        topic,
		Balancer:     &kafkago.Hash{},
		RequiredAcks: kafkago.RequireOne,
		// Concurrent requests share batches; a small timeout keeps p99 low.
		BatchTimeout: 2 * time.Millisecond,
		BatchSize:    500,
		WriteTimeout: time.Second,
		ReadTimeout:  time.Second,
		MaxAttempts:  1, // retries are the caller's decision (breaker + fallback)
	}}
}

func (p *Producer) Publish(ctx context.Context, events []domain.ViewEvent) error {
	if len(events) == 0 {
		return nil
	}
	now := time.Now().UnixMilli()
	msgs := make([]kafkago.Message, len(events))
	for i, e := range events {
		value, _ := json.Marshal(Event{PostID: e.PostID, ViewerID: e.ViewerID, At: now})
		msgs[i] = kafkago.Message{Key: []byte(strconv.FormatInt(e.PostID, 10)), Value: value}
	}
	return p.w.WriteMessages(ctx, msgs...)
}

// Close flushes buffered messages; called on graceful shutdown.
func (p *Producer) Close() error { return p.w.Close() }
