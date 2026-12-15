#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

if [ -z "${TEST_DATABASE_URL:-}" ]; then
    container=$(docker run -d --rm -e POSTGRES_PASSWORD=integration_test -e POSTGRES_DB=meetings_test -p 127.0.0.1::5432 pgvector/pgvector:pg16)
    trap 'docker rm -fv "$container" >/dev/null 2>&1 || true' EXIT
    trap 'exit 1' HUP INT TERM
    attempts=0
    until docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d meetings_test >/dev/null 2>&1; do
        attempts=$((attempts + 1))
        if [ "$attempts" -ge 60 ]; then
            docker logs "$container" >&2
            exit 1
        fi
        sleep 1
    done
    address=$(docker port "$container" 5432/tcp)
    export TEST_DATABASE_URL="postgres://postgres:integration_test@$address/meetings_test?sslmode=disable"
fi

go test -race -count=1 -v ./internal/adapter/postgres
