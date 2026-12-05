// Package consumer applies Kafka view events to PostgreSQL in batches.
//
// Delivery is at-least-once (offsets are committed to Kafka only after the
// PostgreSQL transaction); ApplyStream stores offsets in the same transaction
// and skips redelivered events, so counters are updated exactly once.
// Any number of replicas can run: Kafka assigns each partition to one member
// of the consumer group.
package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"

	kafkago "github.com/segmentio/kafka-go"
	"highload-counters/internal/domain"
	"highload-counters/internal/infrastructure/kafka"
	"highload-counters/pkg/metrics"
)

type Repository interface {
	ApplyStream(context.Context, string, []domain.StreamView) (int, error)
}

type Consumer struct {
	Reader          *kafkago.Reader
	Repo            Repository
	Topic           string
	BatchSize       int
	BatchWait       time.Duration
	PostgresTimeout time.Duration
}

func NewReader(brokers, topic, group string) *kafkago.Reader {
	return kafkago.NewReader(kafkago.ReaderConfig{
		Brokers:        strings.Split(brokers, ","),
		Topic:          topic,
		GroupID:        group,
		MinBytes:       1,
		MaxBytes:       4 << 20,
		MaxWait:        100 * time.Millisecond,
		CommitInterval: 0, // synchronous commit after the DB transaction
		StartOffset:    kafkago.FirstOffset,
	})
}

// Run returns nil on ctx cancellation after the current batch is finished.
func (c *Consumer) Run(ctx context.Context) error {
	for {
		batch, err := c.fetch(ctx)
		if len(batch) == 0 {
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				slog.Error("kafka fetch failed", "error", err)
				sleep(ctx, time.Second)
			}
			continue
		}
		// Finish the batch even if shutdown started: it is bounded by
		// PostgresTimeout x retries and keeps offsets consistent.
		if err := c.apply(context.WithoutCancel(ctx), batch); err != nil {
			return err
		}
	}
}

// fetch collects up to BatchSize messages or whatever arrives in BatchWait.
func (c *Consumer) fetch(ctx context.Context) ([]kafkago.Message, error) {
	var batch []kafkago.Message
	deadline, cancel := context.WithTimeout(ctx, c.BatchWait)
	defer cancel()
	for len(batch) < c.BatchSize {
		fctx := deadline
		if len(batch) == 0 {
			fctx = ctx // block until the first message
		}
		m, err := c.Reader.FetchMessage(fctx)
		if err != nil {
			if len(batch) > 0 && errors.Is(err, context.DeadlineExceeded) {
				return batch, nil
			}
			return batch, err
		}
		batch = append(batch, m)
	}
	return batch, nil
}

func (c *Consumer) apply(ctx context.Context, batch []kafkago.Message) error {
	events := make([]domain.StreamView, 0, len(batch))
	for _, m := range batch {
		var e kafka.Event
		if err := json.Unmarshal(m.Value, &e); err != nil || e.PostID <= 0 {
			metrics.ConsumerSkipped.Add(1)
			slog.Warn("skipping malformed view event", "partition", m.Partition, "offset", m.Offset)
			e.PostID = 0 // still advances the offset
		}
		events = append(events, domain.StreamView{Partition: m.Partition, Offset: m.Offset, PostID: e.PostID})
	}
	// Retry with exponential backoff and jitter: PostgreSQL being down must
	// not lose or skip events, the consumer just stops advancing.
	backoff := 100 * time.Millisecond
	for attempt := 1; ; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, c.PostgresTimeout)
		applied, err := c.Repo.ApplyStream(pctx, c.Topic, events)
		cancel()
		if err == nil {
			metrics.ConsumerApplied.Add(int64(applied))
			break
		}
		metrics.ConsumerRetries.Add(1)
		slog.Warn("apply view batch failed, retrying", "attempt", attempt, "error", err)
		sleep(ctx, backoff+time.Duration(rand.Int64N(int64(backoff))))
		backoff = min(backoff*2, 5*time.Second)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// A failed commit only causes redelivery, which ApplyStream de-duplicates.
	if err := c.Reader.CommitMessages(cctx, batch...); err != nil {
		slog.Warn("kafka commit failed; batch will be redelivered and skipped", "error", err)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
