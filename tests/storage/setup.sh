#!/usr/bin/env bash
# Одноразовое создание стенда 04. Существующую установку не переинициализируем.
set -euo pipefail
umask 077
: "${1:?Используйте make docker-storage-init}"
cd "$(dirname "$0")/../.."
state=${AL_STATE:?}
for tool in docker openssl curl psql; do command -v "$tool" >/dev/null; done
[[ $(docker context inspect --format '{{.Endpoints.docker.Host}}') == unix://* ]] || { echo 'Нужен локальный Docker' >&2; exit 1; }
case $(docker info --format '{{.OSType}}/{{.Architecture}}') in
  linux/aarch64|linux/arm64) ;;
  *) echo 'Стенд рассчитан на linux/arm64' >&2; exit 1 ;;
esac
network=${AL_STAND:?}
prefix=$network-v12
binding=fresh
check_volumes() {
  local expected=$1 service container
  shift
  for service in pg s3; do
    container=$("$@" ps -q "$service")
    [[ -n $container && $(docker inspect -f '{{range .Mounts}}{{.Name}}{{end}}' "$container") == "$expected-$service" ]] || {
      echo "Не подтверждён том $expected-$service. Запись отменена." >&2; exit 1;
    }
  done
}
if [[ $1 == --upgrade ]]; then
  # shellcheck source=ops/stand-lock.sh
  source ops/stand-lock.sh
  shift
  previous=$state-pre-v12
  [[ ${OFFLINE:-} == 1 && -z ${AFTERLINK_CONFIG_DIR:-} && -d $state && ! -L $state &&
     ! -e $previous && ! -L $previous && ! -e $state/volumes-v12 && ! -L $state/volumes-v12 ]] || {
    echo "Нужны исходные настройки, свободный $previous и OFFLINE=1." >&2; exit 1;
  }
  schema=$(jq -er .Schema "${BACKUP_DIR:?}/manifest.json")
  [[ $schema == 10 || $schema == 11 ]] || exit 1
  major=18 source_prefix=$network
  if [[ -s $state/volumes-pg19 ]]; then
    [[ $schema == 11 && ! -e $state/volumes-v11 ]] || exit 1
    major=19 source_prefix=$network-pg19
  elif [[ -s $state/volumes-v11 ]]; then
    [[ $schema == 11 ]] || exit 1
    source_prefix=$network-v11
  fi
  check_volumes "$source_prefix" "$@"
  active=$("$@" --profile ui --profile worker ps -q afterlink worker ui)
  [[ -z $active ]] || { echo 'Сначала остановите клиентов, включая UI.' >&2; exit 1; }
  id=$("$@" exec -T pg psql -XqAt -U afterlink -d afterlink_test -v ON_ERROR_STOP=1 -c "SELECT instance_id FROM public.library_meta
    WHERE singleton AND ready AND schema_version=$schema AND current_setting('server_version_num')::int/10000=$major
      AND NOT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database()
      AND pid<>pg_backend_pid() AND backend_type='client backend')")
  [[ $id =~ ^[0-9a-f]{32}$ && $id == "$(jq -er .Library "${BACKUP_DIR:?}/manifest.json")" ]] || {
    echo 'Не подтверждены остановка записи и принадлежность копии исходной библиотеке.' >&2; exit 1;
  }
  manifest=$(shasum -a 256 < "$BACKUP_DIR/manifest.json")
  manifest=${manifest%% *}
  [[ $manifest =~ ^[0-9a-f]{64}$ && $manifest == "$(<"$BACKUP_DIR/manifest.sha256")" ]] || {
    echo 'Не совпала контрольная сумма манифеста.' >&2; exit 1;
  }
  binding="upgrade $manifest"
  docker network inspect "$network" >/dev/null
elif docker network inspect "$network" >/dev/null 2>&1 || [[ -e $state ]]; then
  echo 'Сеть или каталог стенда уже существует. Проверьте состояние перед повторной установкой.' >&2
  exit 1
fi
for service in pg s3; do
  name="$prefix-$service"
  if docker volume inspect "$name" >/dev/null 2>&1 ||
     { [[ $binding == fresh ]] && docker container inspect "$network-$service" >/dev/null 2>&1; }; then
    echo "Том $name или контейнер $network-$service уже существует. Проверьте make docker-storage-resources." >&2
    exit 1
  fi
done
make docker-storage-pull
pg_admin=$(openssl rand -hex 24)
s3_admin=$(openssl rand -hex 10)
s3_secret=$(openssl rand -hex 20)
PGPASSWORD=$(openssl rand -hex 24)
AWS_ACCESS_KEY_ID=$(openssl rand -hex 10)
AWS_SECRET_ACCESS_KEY=$(openssl rand -hex 20)
mkdir -p "$(dirname "$state")"
if [[ $binding != fresh ]]; then
  make docker-storage-stop
  mv "$state" "$previous"
  mkdir "$state"
else
  mkdir "$state"
  docker network create --label "afterlink.stand=$AL_LABEL" --opt com.docker.network.bridge.enable_ip_masquerade=false "$network" >/dev/null
fi
printf 'POSTGRES_PASSWORD=%s\n' "$pg_admin" >"$state/pg.env"
printf 'RUSTFS_ACCESS_KEY=%s\nRUSTFS_SECRET_KEY=%s\n' "$s3_admin" "$s3_secret" >"$state/s3.env"
cat >"$state/client.env" <<EOF
PGHOST=127.0.0.1
PGPORT=$AL_PG_PORT
PGDATABASE=$AL_DB
PGUSER=afterlink
PGPASSWORD=$PGPASSWORD
AWS_ENDPOINT_URL_S3=http://127.0.0.1:$AL_S3_PORT
AWS_REGION=us-east-1
AWS_ACCESS_KEY_ID=$AWS_ACCESS_KEY_ID
AWS_SECRET_ACCESS_KEY=$AWS_SECRET_ACCESS_KEY
S3_BUCKET=$AL_BUCKET
EOF
for service in pg s3; do
  docker volume create --label "afterlink.stand=$AL_LABEL" "$prefix-$service" >/dev/null
done
printf '%s\n' "$binding" >"$state/volumes-v12"
make docker-storage-up
check_volumes "$prefix" "$@"

"$@" exec -T pg psql -X -U postgres -v ON_ERROR_STOP=1 <<SQL
CREATE ROLE afterlink LOGIN PASSWORD '$PGPASSWORD';
CREATE DATABASE $AL_DB OWNER afterlink;
SQL
export AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY
"$@" exec -T -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY s3 sh -es -- "$AL_BUCKET" <<'SH'
HOME=$(mktemp -d)
export HOME
trap 'rm -rf "$HOME"' EXIT
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY" >/dev/null
rc bucket create "local/$1" >/dev/null
cat >"$HOME/policy.json" <<JSON
{"Version":"2012-10-17","Statement":[
  {"Effect":"Allow","Action":["s3:ListBucket","s3:GetBucketLocation"],"Resource":["arn:aws:s3:::$1"]},
  {"Effect":"Allow","Action":["s3:GetObject","s3:PutObject"],"Resource":["arn:aws:s3:::$1/*"]}
]}
JSON
rc admin policy create local afterlink "$HOME/policy.json" >/dev/null
rc admin user add local "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY" >/dev/null
rc admin policy attach local afterlink --user "$AWS_ACCESS_KEY_ID" >/dev/null
SH
make docker-storage-check
