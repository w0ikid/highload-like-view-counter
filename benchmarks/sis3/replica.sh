#!/bin/sh
# Streaming replica: copy the primary once, then follow its WAL (async).
set -eu
PGDATA=/var/lib/postgresql/data
if [ ! -s "$PGDATA/PG_VERSION" ]; then
  until pg_basebackup -h postgres -U bench -D "$PGDATA" -R -X stream -P; do
    echo "waiting for primary"; sleep 1
  done
fi
chmod 0700 "$PGDATA"
# postgresql.auto.conf is copied once by pg_basebackup; later ALTER SYSTEM on
# the primary does not reach the replica, so tune it with -c flags here.
exec postgres -D "$PGDATA" -c hot_standby=on -c hot_standby_feedback=on \
  -c shared_preload_libraries=pg_stat_statements -c track_io_timing=on "$@"
