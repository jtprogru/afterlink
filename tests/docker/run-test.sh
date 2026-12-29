#!/usr/bin/env bash
# Только выбор ветви. Docker и дочерний make заменены функциями оболочки.
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME="$work" DOCKER_HOST=unix:///mock.sock
unset DATA_DIR COMPOSE_FILE COMPOSE_PROJECT_NAME AFTERLINK_CONFIG_DIR AFTERLINK_RUN_SMOKE AFTERLINK_INSTALLATION OFFLINE BACKUP_DIR
state="$HOME/.config/afterlink/stand-04"
export AL_STATE=$state
unset AFTERLINK_PORT AFTERLINK_API_PORT COMPOSE_ENV_FILES
mkdir -p "${state%/*}"
ln -s "$PWD/ops" "$work/ops"
ln -s "$PWD/frontend" "$work/frontend"
cd "$work"
make() {
  echo "$*" >>"$work/calls"
  [[ $* != "${fail_stage:-}" ]]
}
docker() {
  case "$1 $2" in
    'volume ls'|'network ls'|'ps -a')
      if [[ ${offline:-} ]]; then return 1; fi
      if [[ ${present:-} ]]; then
        case $1 in
          volume) echo afterlink-04-v12-pg; if [[ ! ${missing:-} ]]; then echo afterlink-04-v12-s3; fi ;;
          network) echo afterlink-04 ;;
        esac
      elif [[ $1 == volume && ${old:-} ]]; then echo afterlink-04-pg19-pg; fi ;;
    'volume inspect'|'network inspect') echo 04 ;;
    *) echo "Неожиданный вызов: $*" >&2; return 2 ;;
  esac
}
check() {
  local want=$1 calls=$2 code=0
  : >"$work/calls"
  # shellcheck source=/dev/null
  (set -e; source ops/run.sh) >"$work/out" 2>&1 &
  wait $! || code=$?
  if [[ $code == 0 && $want != ok || $code != 0 && $want == ok || $(<"$work/calls") != "$calls" ]]; then
    echo "Неожиданный запуск ($want, код $code): $(<"$work/calls"); $(<"$work/out")" >&2; exit 1
  fi
  if [[ $want == ok ]]; then grep -q 'http://127.0.0.1:18000/' "$work/out"; fi
}
check ok $'docker-storage-init SPLIT_UI=1\ndocker-init SPLIT_UI=1\ndocker-up SPLIT_UI=1'
fail_stage='docker-storage-init SPLIT_UI=1' check fail 'docker-storage-init SPLIT_UI=1'
fail_stage='docker-init SPLIT_UI=1' check fail $'docker-storage-init SPLIT_UI=1\ndocker-init SPLIT_UI=1'
old=1 check fail ''
# Одноразовый запуск не должен принять даже один порт или идентификатор рабочей пары.
mkdir "$work/afterlink-run-0000000000000000"
AFTERLINK_RUN_SMOKE="$work/afterlink-run-0000000000000000" SMOKE_PG_PORT=15432 SMOKE_S3_PORT=25001 AFTERLINK_PORT=25002 AFTERLINK_API_PORT=25003 check fail ''
AFTERLINK_RUN_SMOKE="$work/afterlink-run-0000000000000000" SMOKE_PG_PORT=25000 SMOKE_S3_PORT=25001 AFTERLINK_PORT=25002 AFTERLINK_API_PORT=25003 check fail ''
offline=1 check fail ''
DATA_DIR=/old check fail ''
COMPOSE_FILE=other.yaml check fail ''
DOCKER_HOST=tcp://example.invalid check fail ''
AFTERLINK_PORT=18080 check fail ''
OFFLINE=1 check fail ''
mkdir "$state.run-lock"
check fail ''
# shellcheck source=/dev/null
(export OFFLINE=1; set -- create; source ops/storage.sh) >"$work/cold" 2>&1 &
if wait $! || ! grep -q 'run-lock' "$work/cold"; then echo 'Холодная операция не проверила блокировку' >&2; exit 1; fi
rmdir "$state.run-lock"
ln -s absent .afterlink-local
check fail ''
rm .afterlink-local
mkdir "$state-pre-v12"
check fail ''
rmdir "$state-pre-v12"
present=1
check fail ''
mkdir "$state"
check fail ''
echo fresh >"$state/volumes-v12"
echo POSTGRES_PASSWORD=x >"$state/pg.env"
echo RUSTFS_SECRET_KEY=x >"$state/s3.env"
printf '%s\n' PGHOST=127.0.0.1 PGPORT=15432 PGDATABASE=afterlink_test PGUSER=afterlink PGPASSWORD=x AWS_ENDPOINT_URL_S3=http://127.0.0.1:19000 S3_BUCKET=afterlink-test AWS_REGION=us-east-1 AWS_ACCESS_KEY_ID=x AWS_SECRET_ACCESS_KEY=x >"$state/client.env"
check ok 'docker-up SPLIT_UI=1'
fail_stage='docker-up SPLIT_UI=1' check fail 'docker-up SPLIT_UI=1'
missing=1 check fail ''
touch "$state/volumes-v11"
check fail ''
rm "$state/volumes-v11"
echo PGPORT=5432 >>"$state/client.env"
check fail ''
echo 'Выбор установки и отказы до init проверены без Docker'
