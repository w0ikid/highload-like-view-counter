// Package metrics exposes process counters through expvar (/debug/vars).
// Enough for the SIS4 load test: cache hit ratio, Kafka fallbacks, breaker
// transitions and consumer throughput, without a Prometheus dependency.
package metrics

import "expvar"

var (
	CacheHits       = expvar.NewInt("cache_hits")
	CacheMisses     = expvar.NewInt("cache_misses")
	CacheErrors     = expvar.NewInt("cache_errors")
	KafkaPublished  = expvar.NewInt("kafka_published_events")
	KafkaFallback   = expvar.NewInt("kafka_fallback_events")
	BreakerOpened   = expvar.NewInt("breaker_opened")
	ConsumerApplied = expvar.NewInt("consumer_applied_events")
	ConsumerSkipped = expvar.NewInt("consumer_skipped_events")
	ConsumerRetries = expvar.NewInt("consumer_retries")
)
