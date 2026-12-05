package counters

import (
	"context"
	"highload-counters/internal/domain"
)

type Repository interface {
	SetLike(context.Context, int64, int64, bool) error
	RequirePosts(context.Context, []int64) error
	GetCounters(context.Context, int64, []int64) ([]domain.Counter, error)
}
type ViewStore interface {
	Record(context.Context, []domain.ViewEvent) (domain.RecordViewsResult, error)
}

// ViewDeduper splits deduplication from counting for the Kafka pipeline.
type ViewDeduper interface {
	Dedup(context.Context, []domain.ViewEvent) ([]domain.ViewEvent, error)
	AddPending(context.Context, []domain.ViewEvent) error
	Forget(context.Context, []domain.ViewEvent) error
}

// ViewSink receives deduplicated view events (Kafka).
type ViewSink interface {
	Publish(context.Context, []domain.ViewEvent) error
}
