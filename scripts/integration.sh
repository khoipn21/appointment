#!/bin/sh
set -eu

# Never reuse the demo database or a caller's TEST_DATABASE_URL.
password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
db=$(docker run --detach --rm --publish 127.0.0.1::5432 \
    --tmpfs /var/lib/postgresql/data \
    --env POSTGRES_DB=scheduler_test --env POSTGRES_PASSWORD="$password" \
    postgres:17-alpine)
trap 'docker rm -f "$db" >/dev/null' EXIT
trap 'exit 1' HUP INT TERM

# The temporary server used by initdb accepts sockets before TCP is ready.
tries=0
until docker exec "$db" pg_isready -q -h 127.0.0.1 -U postgres -d scheduler_test; do
    tries=$((tries + 1))
    if [ "$tries" -ge 30 ]; then
        echo 'Test PostgreSQL did not become ready' >&2
        exit 1
    fi
    sleep 1
done

address=$(docker port "$db" 5432/tcp)
TEST_DATABASE_URL="postgres://postgres:$password@$address/scheduler_test?sslmode=disable" \
    go test -tags=integration -race -p 1 -count=1 ./integration/... ./internal/notify
