package postgres

import (
	"os"
	"strconv"
	"time"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
)

// Open configures the client-side pool. POSTGRES_MAX_OPEN_CONNS and
// POSTGRES_MAX_IDLE_CONNS override the SIS2 defaults (20/10) so SIS3 can
// compare pool sizes and PgBouncer without rebuilding.
func Open(dsn string) (*sqlx.DB, error) {
	db, err := sqlx.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(envInt("POSTGRES_MAX_OPEN_CONNS", 20))
	db.SetMaxIdleConns(envInt("POSTGRES_MAX_IDLE_CONNS", 10))
	db.SetConnMaxLifetime(30 * time.Minute)
	return db, nil
}

func envInt(key string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return fallback
}
