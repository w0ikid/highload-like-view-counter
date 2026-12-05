package counters

import (
	"context"
	"errors"
	"highload-counters/internal/domain"
	"highload-counters/pkg/breaker"
	"highload-counters/pkg/metrics"
	"log/slog"
	"time"
)

type Service struct {
	repo                          Repository
	views                         ViewStore
	postgresTimeout, redisTimeout time.Duration
	kafka                         *kafkaPipeline
}

type kafkaPipeline struct {
	dedup   ViewDeduper
	sink    ViewSink
	breaker *breaker.Breaker
	timeout time.Duration
}

// WithKafka switches RecordViews to: Redis dedup -> Kafka publish guarded by
// a circuit breaker -> on failure, fallback to the Redis pending hash that the
// worker flushes. Views are lost only if Kafka and Redis both fail, and then
// the dedup keys are released and the client gets 503 so it can retry.
func (s *Service) WithKafka(dedup ViewDeduper, sink ViewSink, b *breaker.Breaker, timeout time.Duration) *Service {
	s.kafka = &kafkaPipeline{dedup, sink, b, timeout}
	return s
}

func New(repo Repository, views ViewStore, pgTimeout, redisTimeout time.Duration) *Service {
	return &Service{repo: repo, views: views, postgresTimeout: pgTimeout, redisTimeout: redisTimeout}
}
func userValid(userID int64) error {
	if userID <= 0 {
		return domain.ErrUnauthorized
	}
	return nil
}
func (s *Service) SetLike(ctx context.Context, userID, postID int64, liked bool) error {
	if err := userValid(userID); err != nil {
		return err
	}
	if postID <= 0 {
		return domain.ErrPostIDInvalid
	}
	dependency, cancel := context.WithTimeout(ctx, s.postgresTimeout)
	defer cancel()
	return dependencyError(ctx, s.repo.SetLike(dependency, userID, postID, liked))
}
func (s *Service) RecordViews(ctx context.Context, userID int64, events []domain.ViewEvent) (domain.RecordViewsResult, error) {
	var zero domain.RecordViewsResult
	if err := userValid(userID); err != nil {
		return zero, err
	}
	if len(events) < 1 || len(events) > domain.MaxViewEvents {
		return zero, domain.ErrViewBatchInvalid
	}
	ids := make([]int64, 0, len(events))
	seen := map[int64]bool{}
	for _, event := range events {
		if event.PostID <= 0 || event.ViewerID <= 0 {
			return zero, domain.ErrViewEventInvalid
		}
		if !seen[event.PostID] {
			ids = append(ids, event.PostID)
			seen[event.PostID] = true
		}
	}
	pgCtx, cancel := context.WithTimeout(ctx, s.postgresTimeout)
	err := s.repo.RequirePosts(pgCtx, ids)
	cancel()
	if err != nil {
		return zero, dependencyError(ctx, err)
	}
	if s.kafka != nil {
		return s.recordViaKafka(ctx, events)
	}
	redisCtx, cancel := context.WithTimeout(ctx, s.redisTimeout)
	defer cancel()
	out, err := s.views.Record(redisCtx, events)
	return out, dependencyError(ctx, err)
}

func (s *Service) recordViaKafka(ctx context.Context, events []domain.ViewEvent) (domain.RecordViewsResult, error) {
	k := s.kafka
	redisCtx, cancel := context.WithTimeout(ctx, s.redisTimeout)
	accepted, err := k.dedup.Dedup(redisCtx, events)
	cancel()
	if err != nil {
		return domain.RecordViewsResult{}, dependencyError(ctx, err)
	}
	out := domain.RecordViewsResult{Accepted: len(accepted), Duplicates: len(events) - len(accepted)}
	if len(accepted) == 0 {
		return out, nil
	}
	err = k.breaker.Do(func() error {
		kctx, cancel := context.WithTimeout(ctx, k.timeout)
		defer cancel()
		return k.sink.Publish(kctx, accepted)
	})
	if err == nil {
		metrics.KafkaPublished.Add(int64(len(accepted)))
		return out, nil
	}
	if !errors.Is(err, breaker.ErrOpen) {
		slog.WarnContext(ctx, "kafka publish failed, falling back to redis buffer", "error", err)
	}
	redisCtx, cancel = context.WithTimeout(ctx, s.redisTimeout)
	defer cancel()
	if err = k.dedup.AddPending(redisCtx, accepted); err == nil {
		metrics.KafkaFallback.Add(int64(len(accepted)))
		return out, nil
	}
	forget, stop := context.WithTimeout(context.Background(), s.redisTimeout)
	defer stop()
	_ = k.dedup.Forget(forget, accepted)
	return domain.RecordViewsResult{}, dependencyError(ctx, err)
}
func (s *Service) GetCounters(ctx context.Context, userID int64, ids []int64) ([]domain.Counter, error) {
	if err := userValid(userID); err != nil {
		return nil, err
	}
	if len(ids) < 1 || len(ids) > domain.MaxCounterPosts {
		return nil, domain.ErrCounterBatchInvalid
	}
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return nil, domain.ErrCounterBatchInvalid
		}
		seen[id] = true
	}
	dependency, cancel := context.WithTimeout(ctx, s.postgresTimeout)
	defer cancel()
	out, err := s.repo.GetCounters(dependency, userID, ids)
	return out, dependencyError(ctx, err)
}

// The dependency budget is separate from the overall server deadline.
func dependencyError(parent context.Context, err error) error {
	if err == nil {
		return nil
	}
	if parent.Err() != nil {
		return parent.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return domain.ErrUnavailable
	}
	return err
}
