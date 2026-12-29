#!/usr/bin/env bash
# Только из make run. При любой неоднозначности не создаём новую пару.
set +x
set -euo pipefail
umask 077
fail() { echo "$*" >&2; exit 1; }
refuse() { fail 'Не подтверждена целостность установки. Проверьте make docker-storage-resources и docs/docker.md. Не повторяйте init.'; }
[[ ! ${DATA_DIR+x} ]] || fail 'DATA_DIR больше не поддерживается. Нужны PostgreSQL и RustFS.'
[[ -z ${COMPOSE_FILE:-} && -z ${COMPOSE_PROJECT_NAME:-} && -z ${AFTERLINK_CONFIG_DIR:-} &&
   -z ${COMPOSE_ENV_FILES:-} && -z ${AFTERLINK_INSTALLATION:-} && -z ${OFFLINE:-} && -z ${BACKUP_DIR:-} ]] ||
  fail 'Для make run уберите настройки другого проекта, копирования или восстановления.'
[[ ${DOCKER_HOST:-} == unix:///* ]] || fail 'Нужен локальный Docker через Unix-сокет.'
unset MAKEFLAGS MFLAGS MAKEOVERRIDES GNUMAKEFLAGS DOCKER_CONTEXT COMPOSE_PROFILES
export COMPOSE_FILE=compose.yaml COMPOSE_DISABLE_ENV_FILE=1 AFTERLINK_UI=installed
export AFTERLINK_PORT=${AFTERLINK_PORT:-18000} AFTERLINK_API_PORT=${AFTERLINK_API_PORT:-18080}
sh frontend/nginx-start.sh --check-ports
project=afterlink-04
state="$HOME/.config/afterlink/stand-04"
pg=15432 s3=19000 label=04 database=afterlink_test bucket=afterlink-test
export AFTERLINK_INSTALLATION=compose
if [[ -n ${AFTERLINK_RUN_SMOKE:-} ]]; then
  project=${AFTERLINK_RUN_SMOKE##*/}
  [[ $project =~ ^afterlink-run-[0-9a-f]{16}$ && $AFTERLINK_RUN_SMOKE == /* && -d $AFTERLINK_RUN_SMOKE && ! -L $AFTERLINK_RUN_SMOKE ]] || refuse
  state=$AFTERLINK_RUN_SMOKE/stand-04
  label=$project database=afterlink_slice bucket=afterlink-slice
  pg=${SMOKE_PG_PORT:?} s3=${SMOKE_S3_PORT:?}
  for port in "$pg" "$s3" "$AFTERLINK_PORT" "$AFTERLINK_API_PORT"; do
    [[ $port =~ ^[1-6][0-9]{4}$ && $port -gt 20000 && $port -le 65535 ]] || refuse
  done
  export AFTERLINK_INSTALLATION='' AFTERLINK_CONFIG_DIR="$state"
fi
[[ $pg != "$s3" && $AFTERLINK_PORT != "$pg" && $AFTERLINK_PORT != "$s3" && $AFTERLINK_API_PORT != "$pg" && $AFTERLINK_API_PORT != "$s3" ]] || refuse
[[ $AL_STAND == "$project" && $AL_STATE == "$state" && $AL_LABEL == "$label" && $AL_DB == "$database" && $AL_BUCKET == "$bucket" &&
   $AL_PG_PORT == "$pg" && $AL_S3_PORT == "$s3" ]] || refuse
export COMPOSE_PROJECT_NAME=$project
# shellcheck source=ops/stand-lock.sh
source ops/stand-lock.sh
# Ошибка обращения к Docker не равна отсутствию ресурсов.
volumes=$(docker volume ls --format '{{.Name}}')
networks=$(docker network ls --format '{{.Name}}')
containers=$(docker ps -a --format '{{.Names}}')
if [[ ! -e $state && ! -L $state ]]; then
  [[ -n ${AFTERLINK_RUN_SMOKE:-} || ! -e .afterlink-local && ! -L .afterlink-local ]] || refuse
  for path in "$state"-*; do [[ ! -e $path && ! -L $path ]] || refuse; done
  if grep -Eq "^${project}([-_]|$)" <<<"$volumes
$networks
$containers"; then refuse; fi
  make docker-storage-init SPLIT_UI=1
  make docker-init SPLIT_UI=1
else
  [[ -d $state && ! -L $state ]] || refuse
  for file in client.env pg.env s3.env volumes-v12; do
    [[ -f $state/$file && -s $state/$file && ! -L $state/$file ]] || refuse
  done
  for file in volumes-pg19 volumes-v11; do [[ ! -e $state/$file && ! -L $state/$file ]] || refuse; done
  [[ $(<"$state/volumes-v12") =~ ^(fresh|(upgrade|restore)\ [0-9a-f]{64})$ ]] || refuse
  # Не исполняем client.env и не печатаем значения реквизитов.
  for field in PGHOST=127.0.0.1 PGPORT="$pg" PGUSER=afterlink PGDATABASE="$database" AWS_REGION=us-east-1 AWS_ENDPOINT_URL_S3="http://127.0.0.1:$s3" S3_BUCKET="$bucket"; do
    [[ $(grep "^${field%%=*}=" "$state/client.env") == "$field" ]] || refuse
  done
  for field in PGPASSWORD AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY; do grep -q "^$field=." "$state/client.env" || refuse; done
  grep -Fxq "$project" <<<"$networks" || refuse
  [[ $(docker network inspect -f '{{index .Labels "afterlink.stand"}}' "$project") == "$label" ]] || refuse
  for service in pg s3; do
    name=$project-v12-$service
    grep -Fxq "$name" <<<"$volumes" || refuse
    [[ $(docker volume inspect -f '{{index .Labels "afterlink.stand"}}' "$name") == "$label" ]] || refuse
    if grep -Fxq "$project-$service" <<<"$containers"; then
      [[ $(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}:{{range .Mounts}}{{.Name}}{{end}}' "$project-$service") == "$project:$name" ]] || refuse
    fi
  done
fi
AFTERLINK_STARTING=1 make docker-up SPLIT_UI=1
printf 'Afterlink: http://127.0.0.1:%s/\n' "$AFTERLINK_PORT"
