#!/usr/bin/env bash
# Холодные операции в текущем Compose-проекте. Реквизиты не передаются аргументами.
set +x
set -euo pipefail
umask 077
[[ ${OFFLINE:-} == 1 ]] || { echo 'Сначала остановите запись и подтвердите OFFLINE=1.' >&2; exit 1; }
state="$HOME/.config/afterlink/stand-04"
# shellcheck source=ops/stand-lock.sh
source ops/stand-lock.sh
active=$(docker compose ps -q afterlink worker)
[[ -z $active ]] || { echo 'Сначала make docker-app-stop.' >&2; exit 1; }
[[ $(docker compose port pg 5432) == 127.0.0.1:15432 && $(docker compose port s3 9000) == 127.0.0.1:19000 ]] || exit 1
[[ $1 == check || -s $state/volumes-v12 ]] || { echo 'Нужна пара схемы 12. См. docs/docker.md.' >&2; exit 1; }
unset "${!PG@}" "${!AWS_@}" S3_BUCKET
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
    dist/afterlink-backup "$1" --dir "$BACKUP_DIR" --offline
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
  *) exit 2 ;;
esac
