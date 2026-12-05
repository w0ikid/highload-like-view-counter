package redis

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
	"highload-counters/internal/domain"
	"highload-counters/pkg/metrics"
)

// CounterRepository is the PostgreSQL repository the cache sits in front of.
type CounterRepository interface {
	SetLike(context.Context, int64, int64, bool) error
	RequirePosts(context.Context, []int64) error
	GetCounters(context.Context, int64, []int64) ([]domain.Counter, error)
}

// CachedCounters is a cache-aside decorator over the counter repository.
//
//   - RequirePosts: post existence is cached per post (posts are never
//     deleted by the API), so the hot views path skips PostgreSQL.
//   - GetCounters: the whole response is cached per user in one hash
//     (field = requested id list) for a short TTL. SetLike deletes the
//     user's hash, so a user always sees their own like immediately; likes of
//     other users and new views appear after at most TTL.
//   - Concurrent misses for the same key collapse into one PostgreSQL query
//     (singleflight), which protects the database from a cache stampede.
//   - The cache fails open: any Redis error is counted and the request goes
//     to PostgreSQL, so a Redis outage degrades latency, not availability.
type CachedCounters struct {
	Inner              CounterRepository
	Client             *goredis.Client
	Prefix             string
	CountersTTL        time.Duration
	ExistsTTL, Timeout time.Duration
	group              singleflight.Group
}

func NewCachedCounters(inner CounterRepository, client *goredis.Client, namespace string, ttl, timeout time.Duration) *CachedCounters {
	return &CachedCounters{Inner: inner, Client: client, Prefix: namespace + ":cache:", CountersTTL: ttl, ExistsTTL: 10 * time.Minute, Timeout: timeout}
}

func (c *CachedCounters) userKey(userID int64) string {
	return c.Prefix + "counters:" + strconv.FormatInt(userID, 10)
}

func (c *CachedCounters) SetLike(ctx context.Context, userID, postID int64, liked bool) error {
	if err := c.Inner.SetLike(ctx, userID, postID, liked); err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	if err := c.Client.Del(rctx, c.userKey(userID)).Err(); err != nil {
		// The like is committed; a stale cached entry expires after TTL.
		metrics.CacheErrors.Add(1)
	}
	return nil
}

func (c *CachedCounters) RequirePosts(ctx context.Context, ids []int64) error {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = c.Prefix + "post:" + strconv.FormatInt(id, 10)
	}
	rctx, cancel := context.WithTimeout(ctx, c.Timeout)
	values, err := c.Client.MGet(rctx, keys...).Result()
	cancel()
	if err != nil {
		metrics.CacheErrors.Add(1)
		return c.Inner.RequirePosts(ctx, ids)
	}
	var missing []int64
	for i, v := range values {
		if v == nil {
			missing = append(missing, ids[i])
		}
	}
	if len(missing) == 0 {
		metrics.CacheHits.Add(1)
		return nil
	}
	metrics.CacheMisses.Add(1)
	if err := c.Inner.RequirePosts(ctx, missing); err != nil {
		return err
	}
	rctx, cancel = context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	pipe := c.Client.Pipeline()
	for _, id := range missing {
		pipe.Set(rctx, c.Prefix+"post:"+strconv.FormatInt(id, 10), "1", c.ExistsTTL)
	}
	if _, err := pipe.Exec(rctx); err != nil {
		metrics.CacheErrors.Add(1)
	}
	return nil
}

func (c *CachedCounters) GetCounters(ctx context.Context, userID int64, ids []int64) ([]domain.Counter, error) {
	key := c.userKey(userID)
	field := joinIDs(ids)
	rctx, cancel := context.WithTimeout(ctx, c.Timeout)
	raw, err := c.Client.HGet(rctx, key, field).Bytes()
	cancel()
	if err == nil {
		var out []domain.Counter
		if json.Unmarshal(raw, &out) == nil {
			metrics.CacheHits.Add(1)
			return out, nil
		}
	}
	if err != nil && err != goredis.Nil {
		metrics.CacheErrors.Add(1)
	}
	metrics.CacheMisses.Add(1)
	v, err, _ := c.group.Do(key+"|"+field, func() (any, error) {
		out, err := c.Inner.GetCounters(ctx, userID, ids)
		if err != nil {
			return nil, err
		}
		if raw, err := json.Marshal(out); err == nil {
			wctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
			pipe := c.Client.Pipeline()
			pipe.HSet(wctx, key, field, raw)
			// NX: only the first write starts the TTL, so the whole user hash
			// expires at most CountersTTL after its oldest entry.
			pipe.ExpireNX(wctx, key, c.CountersTTL)
			if _, err := pipe.Exec(wctx); err != nil {
				metrics.CacheErrors.Add(1)
			}
			cancel()
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]domain.Counter), nil
}

func joinIDs(ids []int64) string {
	var b strings.Builder
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(id, 10))
	}
	return b.String()
}
