#!/usr/bin/env bash
# Только локальный стенд 04. Синтетический объект удаляет администратор, не клиент.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
: "${1:?Используйте make docker-storage-check}"
state="$HOME/.config/afterlink/stand-04"
[[ -f $state/client.env && -s $state/volumes-v12 ]] || { echo 'Нужна новая пустая пара для схемы 12' >&2; exit 1; }
# shellcheck disable=SC1091
source "$state/client.env"
[[ $PGHOST:$PGPORT/$PGDATABASE == 127.0.0.1:15432/afterlink_test && $AWS_ENDPOINT_URL_S3 == http://127.0.0.1:19000 && $S3_BUCKET == afterlink-test ]] || exit 1
"$@" config --quiet pg s3
for service in pg s3; do
  container=$("$@" ps --status running -q "$service")
  [[ -n $container && $(docker inspect -f '{{index .Config.Labels "afterlink.stand"}}:{{range .Mounts}}{{.Name}}{{end}}' "$container") == "04:afterlink-04-v12-$service" ]] || {
    echo "Не подтверждены служба и том схемы 12: $service" >&2
    exit 1
  }
done

[[ $("$@" port pg 5432) == "$PGHOST:$PGPORT" ]] || exit 1
[[ $("$@" port s3 9000) == 127.0.0.1:19000 ]] || exit 1
unset PGSERVICE PGSERVICEFILE PGOPTIONS
export PGHOST PGHOSTADDR=127.0.0.1 PGPORT PGDATABASE PGUSER PGPASSWORD PGCONNECT_TIMEOUT=5
pg_result=$(psql -X -qAt -v ON_ERROR_STOP=1 <<'SQL'
BEGIN;
CREATE TEMP TABLE fts(doc tsvector);
CREATE INDEX ON fts USING gin(doc);
INSERT INTO fts VALUES (to_tsvector('simple','свежесть данных'));
SELECT current_user='afterlink' AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole
  AND current_setting('server_version_num')::int/10000=19 AND current_setting('server_encoding')='UTF8'
  AND EXISTS (SELECT FROM fts WHERE doc @@ plainto_tsquery('simple','свежесть'))
FROM pg_roles WHERE rolname=current_user;
ROLLBACK;
SQL
)
[[ $pg_result == t ]] || { echo 'Проверьте версию PostgreSQL, права, UTF-8 и FTS' >&2; exit 1; }
echo 'PostgreSQL 19: роль, UTF-8, GIN и FTS проверены'

work=$(mktemp -d)
key="stand-check/$(openssl rand -hex 16)"
trap 'rm -rf "$work"' EXIT
endpoint="$AWS_ENDPOINT_URL_S3/$S3_BUCKET"
http=(curl -q -sS --noproxy '*' --connect-timeout 3 --max-time 20 -w '%{http_code}')
s3() {
  printf 'user = "%s:%s"\n' "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY" |
    "${http[@]}" --config - --aws-sigv4 "aws:amz:$AWS_REGION:s3" "$@"
}
expect() {
  [[ $1 == "$2" ]] || { echo "$3: HTTP $2 вместо $1" >&2; exit 1; }
}
expect 200 "$(s3 -o /dev/null "$endpoint?list-type=2&max-keys=1")" 'Список объектов'
expect 403 "$("${http[@]}" -o /dev/null "$endpoint?list-type=2")" 'Анонимный доступ'
expect 404 "$(s3 -o /dev/null "$endpoint/$key")" 'Отсутствующий объект'

put() {
  s3 -H 'If-None-Match: *' -T "$work/$1" -o "$work/$1.xml" "$endpoint/$key"
}
printf 'первая версия' >"$work/a"
printf 'вторая версия' >"$work/b"
put a >"$work/a.code" & a=$!
put b >"$work/b.code" & b=$!
wait "$a"
wait "$b"
codes="$(<"$work/a.code") $(<"$work/b.code")"
case "$codes" in
  '200 412'|'200 409') winner=a; loser=b ;;
  '412 200'|'409 200') winner=b; loser=a ;;
  *) echo "Гонка PUT: $codes; оставлен ключ $key для разбора" >&2; exit 1 ;;
esac
expect 412 "$(put "$winner")" 'Повтор победителя после потери ответа'
expect 412 "$(put "$loser")" 'Повторный PUT с другими байтами'
expect 200 "$(s3 -o "$work/result" "$endpoint/$key")" 'Чтение победителя'
cmp "$work/$winner" "$work/result"
expect 403 "$("${http[@]}" -o /dev/null "$endpoint/$key")" 'Анонимное чтение'
expect 403 "$(s3 -X DELETE -o /dev/null "$endpoint/$key")" 'Удаление клиентом'
# Исключительно сгенерированный ключ. Административные реквизиты остаются внутри контейнера.
"$@" exec -T s3 sh -es -- "$key" <<'SH'
HOME=$(mktemp -d)
export HOME
trap 'rm -rf "$HOME"' EXIT
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY" >/dev/null
rc object remove --force "local/afterlink-test/$1" >/dev/null
SH
expect 404 "$(s3 -o /dev/null "$endpoint/$key")" 'Очистка пробы'
echo "RustFS: PUT $codes, повтор 412, байты совпали, ACL и очистка проверены"
