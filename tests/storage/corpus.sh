#!/usr/bin/env bash
# Отбор и проверка проекций в одноразовой БД, без S3 и стенда 04.
set +x
set -euo pipefail
cd "$(dirname "$0")/../.."
unset "${!PG@}"
host=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
[[ $host == unix:///* ]] || { echo 'Нужен локальный Docker' >&2; exit 1; }
unset DOCKER_CONTEXT
export DOCKER_HOST="$host"
image=$(make -s --no-print-directory docker-storage-images | grep '^postgres@sha256:')

pg=''
cleanup() {
  if [[ -n $pg ]]; then docker rm -fv "$pg" >/dev/null; fi
}
trap cleanup EXIT
POSTGRES_PASSWORD=$(openssl rand -hex 24)
export POSTGRES_PASSWORD
pg=$(docker run --pull never -d --rm --log-driver none -p 127.0.0.1::5432 \
  --tmpfs /var/lib/postgresql:rw,size=1g -e POSTGRES_PASSWORD "$image")
unset POSTGRES_PASSWORD
until docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres; do
  (( SECONDS < 30 )) || { echo 'PostgreSQL не готов' >&2; exit 1; }
  sleep 1
done

PGPASSWORD=$(openssl rand -hex 24)
if ! docker exec -i "$pg" psql -Xq -U postgres -v ON_ERROR_STOP=1 2>/dev/null <<SQL
CREATE ROLE afterlink LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '$PGPASSWORD';
CREATE DATABASE afterlink_corpus OWNER afterlink;
SQL
then
  echo 'Не удалось создать роль или БД PostgreSQL' >&2
  exit 1
fi
addr=$(docker port "$pg" 5432/tcp)
export PGHOST=127.0.0.1 PGPORT="${addr##*:}" PGUSER=afterlink PGDATABASE=afterlink_corpus PGPASSWORD
go test -count=1 -timeout=4m -v -tags=pgapp,pgcorpus -run '^TestPostgresCorpus$' ./internal/postgres |
  awk '{ print } $1 == "---" && $2 == "PASS:" { passed[$3]=1 }
    END { if (!passed["TestPostgresCorpus/100"] || !passed["TestPostgresCorpus/5000"]) {
      fflush(); print "Не подтверждены оба размера поискового корпуса" > "/dev/stderr"; exit 1
    }}'
