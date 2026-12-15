#!/bin/sh
# Run the PostgreSQL contracts on disposable servers: plain PostgreSQL 18.7
# without pgvector, and PostgreSQL 18.7 with pgvector.
set -eu
pg=
pgv=
cleanup() {
    if [ -n "$pg" ]; then docker rm -fv "$pg" >/dev/null; fi
    if [ -n "$pgv" ]; then docker rm -fv "$pgv" >/dev/null; fi
}
trap cleanup EXIT
pg=$(docker run -d --rm -e POSTGRES_PASSWORD=test -e POSTGRES_DB=lore -p 127.0.0.1::5432 postgres:18.7@sha256:64c8b0d31e4ab6ea665e8426ea406a94bf52de3c05b3a4a8bf713704eefa9328)
pgv=$(docker run -d --rm -e POSTGRES_PASSWORD=test -e POSTGRES_DB=lore -p 127.0.0.1::5432 pgvector/pgvector:pg18@sha256:63e9cea029fb69c2afb405eadc3e39e40d0619028d7745d203c04fd3352d3f2d)
pg_host=$(docker port "$pg" 5432/tcp)
pgv_host=$(docker port "$pgv" 5432/tcp)
attempts=90
until docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres -d lore >/dev/null 2>&1 &&
    docker exec "$pgv" pg_isready -h 127.0.0.1 -U postgres -d lore >/dev/null 2>&1; do
    attempts=$((attempts-1))
    if [ "$attempts" -eq 0 ]; then docker logs "$pg"; docker logs "$pgv"; exit 1; fi
    sleep 1
done
export POSTGRES_DSN="postgres://postgres:test@$pg_host/lore?sslmode=disable"
export PGVECTOR_DSN="postgres://postgres:test@$pgv_host/lore?sslmode=disable"
cd "$(dirname "$0")/.."
"${GO:-go}" test -race -count=1 -tags=integration -run "${RUN:-^TestIntegration}" -v ./...
