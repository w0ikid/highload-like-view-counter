package bootstrap

import (
	"context"
	"github.com/jmoiron/sqlx"
	goredis "github.com/redis/go-redis/v9"
	"highload-counters/internal/infrastructure/kafka"
	"highload-counters/internal/infrastructure/mail"
	"highload-counters/internal/infrastructure/postgres"
	counterrepo "highload-counters/internal/infrastructure/postgres/counter"
	"highload-counters/internal/infrastructure/postgres/credential"
	"highload-counters/internal/infrastructure/postgres/passwordreset"
	"highload-counters/internal/infrastructure/postgres/session"
	"highload-counters/internal/infrastructure/postgres/user"
	redisstore "highload-counters/internal/infrastructure/redis"
	"highload-counters/internal/infrastructure/sqltx"
	"highload-counters/internal/infrastructure/token"
	"highload-counters/internal/usecase/auth"
	"highload-counters/internal/usecase/counters"
	"highload-counters/internal/worker"
	"highload-counters/internal/worker/consumer"
	"highload-counters/pkg/breaker"
	"highload-counters/pkg/metrics"
	"log/slog"
)

type Deps struct {
	Counters *counters.Service
	Worker   *worker.Worker
	Auth     *auth.Service
	DB       *sqlx.DB
	Replica  *sqlx.DB // nil unless POSTGRES_REPLICA_DSN is set
	Redis    *goredis.Client
	Producer *kafka.Producer // nil unless VIEW_PIPELINE=kafka
	Consumer *consumer.Consumer
}

func NewDeps(c Config) (*Deps, error) {
	db, err := postgres.Open(c.PostgresDSN)
	if err != nil {
		return nil, err
	}
	service := auth.New(user.New(db), credential.New(db), session.New(db), passwordreset.New(db), sqltx.NewManager(db),
		token.New(c.JWTSecret, c.AccessTTL), &mail.Sender{Addr: c.SMTPAddr, From: c.MailFrom, ResetURL: c.PasswordResetURL, Timeout: c.SMTPTimeout},
		auth.Config{RefreshTTL: c.RefreshTTL, ResetTTL: c.ResetTTL, DBTimeout: c.PostgresTimeout})
	redis := redisstore.New(c.RedisAddr, c.RedisTimeout)
	views := redisstore.NewViews(redis, c.RedisNamespace, c.ViewTTL)
	var replica *sqlx.DB
	if c.PostgresReplicaDSN != "" {
		if replica, err = postgres.Open(c.PostgresReplicaDSN); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	// The worker keeps the primary-only repository: it writes and reconciles.
	repo := counterrepo.New(db)
	var reads counters.Repository = counterrepo.New(db).WithReader(replica)
	if c.CacheEnabled {
		reads = redisstore.NewCachedCounters(reads, redis, c.RedisNamespace, c.CacheTTL, c.RedisTimeout)
	}
	d := &Deps{DB: db, Replica: replica, Redis: redis, Auth: service,
		Counters: counters.New(reads, views, c.PostgresTimeout, c.RedisTimeout),
		Worker:   &worker.Worker{DB: db, Store: views, Repo: repo, FlushInterval: c.FlushInterval, ReconcileInterval: c.ReconcileInterval, Budget: c.WorkerBudget, PostgresTimeout: c.PostgresTimeout, RedisTimeout: c.RedisTimeout},
		Consumer: &consumer.Consumer{Repo: repo, Topic: c.KafkaTopic, BatchSize: 1000, BatchWait: c.ConsumerBatchWait, PostgresTimeout: c.PostgresTimeout}}
	if c.ViewPipeline == "kafka" {
		d.Producer = kafka.NewProducer(c.KafkaBrokers, c.KafkaTopic)
		b := breaker.New(5, c.BreakerCooldown)
		b.OnChange = func(from, to breaker.State) {
			slog.Warn("kafka circuit breaker", "from", from.String(), "to", to.String())
			if to == breaker.Open {
				metrics.BreakerOpened.Add(1)
			}
		}
		d.Counters.WithKafka(views, d.Producer, b, c.KafkaTimeout)
	}
	return d, nil
}

func (d *Deps) Close() {
	if d.Producer != nil {
		_ = d.Producer.Close()
	}
	_ = d.Redis.Close()
	_ = d.DB.Close()
	if d.Replica != nil {
		_ = d.Replica.Close()
	}
}

func (d *Deps) Ready(ctx context.Context, c Config) error {
	pgCtx, cancel := context.WithTimeout(ctx, c.PostgresTimeout)
	err := d.DB.PingContext(pgCtx)
	cancel()
	if err != nil {
		return err
	}
	redisCtx, cancel := context.WithTimeout(ctx, c.RedisTimeout)
	defer cancel()
	return d.Redis.Ping(redisCtx).Err()
}
