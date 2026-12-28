#!/usr/bin/env bash
# Холодные операции в текущем Compose-проекте. Реквизиты не передаются аргументами.
set +x
set -euo pipefail
umask 077
[[ ${OFFLINE:-} == 1 ]] || { echo 'Сначала остановите запись и подтвердите OFFLINE=1.' >&2; exit 1; }
active=$(docker compose ps -q afterlink worker)
[[ -z $active ]] || { echo 'Сначала make docker-app-stop.' >&2; exit 1; }
[[ $(docker compose port pg 5432) == 127.0.0.1:15432 && $(docker compose port s3 9000) == 127.0.0.1:19000 ]] || exit 1
state="$HOME/.config/afterlink/stand-04"
[[ $1 == check || -s $state/volumes-v12 ]] || { echo 'Нужна пара схемы 12. См. docs/docker.md.' >&2; exit 1; }
unset "${!PG@}" "${!AWS_@}" S3_BUCKET AFTERLINK_TARGET_BYTES
set -a
# shellcheck disable=SC1091
source "$state/client.env"
set +a
export AFTERLINK_INSTALLATION=compose
case $1 in
  create|restore|upgrade)
    : "${BACKUP_DIR:?Укажите BACKUP_DIR}"
    if [[ $1 != create ]]; then
      binding=$(<"$state/volumes-v12")
      manifest=$(shasum -a 256 < "$BACKUP_DIR/manifest.json")
      [[ $binding == fresh || $binding == "$1 ${manifest%% *}" ]] || {
        echo 'Нужны тот же комплект и способ восстановления, что при подготовке томов.' >&2; exit 1;
      }
    fi
    exec dist/afterlink-backup "$1" --dir "$BACKUP_DIR" --offline
    ;;
  check)
    app=(docker compose run --rm --no-deps -T afterlink)
    "${app[@]}" status
    "${app[@]}" verify
    report=$("${app[@]}" search status)
    echo "$report"
    [[ " $report " == *' lag=0 '* ]] || exit 1
    docker compose exec -T pg psql -XqAt -U afterlink -d afterlink_test -v ON_ERROR_STOP=1 -c "SELECT
      'schema='||schema_version||' origins='||(SELECT count(*) FROM public.discovery_origins)||
      ' observations='||(SELECT count(*) FROM public.feed_seen)||' keys='||(SELECT count(*) FROM public.feed_keys)||
      ' last_feed='||(SELECT last_value||':'||is_called FROM public.feeds_feed_id_seq)||
      ' last_discovery='||(SELECT last_value||':'||is_called FROM public.discoveries_discovery_id_seq)
      FROM public.library_meta WHERE singleton AND ready"
    exit 0
    ;;
  enable-deletion|enable-reactions)
    [[ $PGDATABASE == afterlink_test && $S3_BUCKET == afterlink-test && -z ${AFTERLINK_CONFIG_DIR:-} ]] || exit 1
    docker compose run --rm --no-deps -T afterlink status >/dev/null
    extend_schema() {
      { cat ops/offline.sql && cat "$1"; } | docker compose exec -T pg psql -Xq -U afterlink -d afterlink_test -v ON_ERROR_STOP=1 -1 -f -
    }
    if [[ $1 == enable-reactions ]]; then
      extend_schema internal/postgres/reactions.sql
      echo 'Оценки находок включены. Запустите make docker-up.'
      exit 0
    fi
    [[ ! -e $state/delete.env && ! -L $state/delete.env ]] || exit 1
    AFTERLINK_DELETE_ID=$(openssl rand -hex 10)
    AFTERLINK_DELETE_SECRET=$(openssl rand -hex 20)
    export AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
    tmp=$(mktemp "$state/.delete.XXXXXXXX")
    printf 'AFTERLINK_DELETE_ID=%s\nAFTERLINK_DELETE_SECRET=%s\n' "$AFTERLINK_DELETE_ID" "$AFTERLINK_DELETE_SECRET" >"$tmp"
    extend_schema ops/deletion.sql
    docker compose exec -T -e AFTERLINK_DELETE_ID -e AFTERLINK_DELETE_SECRET s3 sh -es -- afterlink-test <ops/deletion-policy.sh >/dev/null 2>&1 || {
      echo 'Не удалось назначить право удаления объектов статей.' >&2; exit 1;
    }
    ln "$tmp" "$state/delete.env"
    rm "$tmp"
    echo 'Удаление из карточки включено. Запустите make docker-up.'
    exit 0
    ;;
  audit-init)
    [[ ! -e $state/auditor.env && ! -L $state/auditor.env ]] || exit 1
    PGUSER=afterlink_auditor
    PGPASSWORD=$(openssl rand -hex 24)
    AWS_ACCESS_KEY_ID=$(openssl rand -hex 10)
    AWS_SECRET_ACCESS_KEY=$(openssl rand -hex 20)
    tmp=$(mktemp "$state/.audit.XXXXXXXX")
    printf 'PGUSER=%s\nPGPASSWORD=%s\nAWS_ACCESS_KEY_ID=%s\nAWS_SECRET_ACCESS_KEY=%s\n' \
      "$PGUSER" "$PGPASSWORD" "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY" >"$tmp"
    docker compose exec -T pg psql -Xq -U postgres -d afterlink_test -v ON_ERROR_STOP=1 2>/dev/null <<SQL
BEGIN;
SELECT 1 FROM public.library_meta LIMIT 0;
CREATE ROLE afterlink_auditor LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '$PGPASSWORD';
REVOKE CREATE, TEMP ON DATABASE afterlink_test FROM PUBLIC;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO afterlink_auditor;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO afterlink_auditor;
COMMIT;
SQL
    docker compose exec -T -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY s3 sh -es >/dev/null 2>&1 <<'SH'
HOME=$(mktemp -d)
export HOME
trap 'rm -rf "$HOME"' EXIT
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY"
cat >"$HOME/policy.json" <<'JSON'
{"Version":"2012-10-17","Statement":[
  {"Effect":"Allow","Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::afterlink-test"]},
  {"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::afterlink-test/*"]}
]}
JSON
rc admin policy create local afterlink-auditor "$HOME/policy.json"
rc admin user add local "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY"
rc admin policy attach local afterlink-auditor --user "$AWS_ACCESS_KEY_ID"
SH
    ln "$tmp" "$state/auditor.env"
    rm "$tmp"
    echo 'Аудитор создан: SELECT, ListBucket и GetObject.'
    exit 0
    ;;
  compare)
    # shellcheck disable=SC1091
    source "$state/auditor.env"
    args=(--compare=PostgreSQL --compare=Kubernetes --compare='"HTTP 429"' --compare=Linux)
    ;;
  dry-run|import)
    AFTERLINK_TARGET_BYTES=$( { docker compose exec -T pg df -Pk /var/lib/postgresql; docker compose exec -T s3 df -Pk /data; } |
      awk '$4 ~ /^[0-9]+$/ { if (!n++ || $4 < min) min=$4 } END { if (n!=2 || min<=1048576) exit 1; printf "%.0f", (min-1048576)*1024 }')
    export AFTERLINK_TARGET_BYTES
    args=()
    if [[ $1 == dry-run ]]; then args=(--dry-run); fi
    ;;
  *) exit 2 ;;
esac
: "${COPY_DIR:?Укажите COPY_DIR с восстановленной SQLite}"
(cd "$COPY_DIR" && shasum -a 256 -c SOURCE.sha256)
exec /usr/bin/sandbox-exec -p '(version 1)(allow default)(deny file-write*)(deny network-outbound)(allow network-outbound (remote ip "localhost:*"))' \
  dist/afterlink-migrate --from-dir "$COPY_DIR/restored" ${args[@]+"${args[@]}"}
