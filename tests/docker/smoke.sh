#!/usr/bin/env bash
# Отдельный проект и том: не используем ни основную библиотеку, ни стенд хранилищ.
set -euo pipefail
cd "$(dirname "$0")/../.."
project="afterlink-smoke-$(openssl rand -hex 6)"
export AFTERLINK_PORT=$((20000 + RANDOM))
url="http://127.0.0.1:$AFTERLINK_PORT"
: "${1:?Используйте make docker-smoke}"
compose=("$@" -f compose.sqlite.yaml -p "$project")
run_make=(make COMPOSE_FILE=compose.sqlite.yaml COMPOSE_PROJECT_NAME="$project")
unset MAKEFLAGS MFLAGS MAKEOVERRIDES GNUMAKEFLAGS COMPOSE_PROFILES
[[ "$("${compose[@]}" config --services)" == afterlink ]] || { echo 'Ожидался только сервис afterlink' >&2; exit 1; }
source_dir=$(mktemp -d)
override="$source_dir/compose.override.yaml"
trap 'if [[ -f $override ]]; then "${compose[@]}" -f "$override" --profile worker down --volumes; fi; rm -rf "$source_dir"; "${compose[@]}" --profile worker down --volumes --rmi local' EXIT
"${run_make[@]}" docker-config docker-build
if "${compose[@]}" run --rm afterlink status --data-dir /library; then
  echo 'В новом томе не должно быть готовой библиотеки' >&2
  exit 1
fi
"${run_make[@]}" docker-init
"${run_make[@]}" docker-up
app=("${compose[@]}" exec -T afterlink)
[[ $("${app[@]}" id -u) != 0 ]]
"${app[@]}" test -s /etc/ssl/certs/ca-certificates.crt
http=(curl -qsS --noproxy '*' --max-time 5)
[[ $("${http[@]}" -f "$url/healthz") == '{"status":"ok"}' ]]
"${http[@]}" -f -o /dev/null "$url/"
"${http[@]}" -f -o /dev/null "$url/static/style.css"
[[ $("${http[@]}" -o /dev/null -w '%{http_code}' -H 'Host: bad.invalid' "$url/healthz") == 400 ]]
[[ $("${http[@]}" -o /dev/null -w '%{http_code}' -X POST "$url/theme") == 403 ]]
# До добавления статьи в библиотеке нет ни заданий, ни лент для внешних запросов.
"${run_make[@]}" docker-verify docker-schedule-once docker-work-once docker-feeds-poll
# Пишем изнутри контейнера: на Mac тот же порт может занять другой процесс.
report=$("${app[@]}" wget -qO- --header='Content-Type: text/uri-list' --post-data='https://habr.com/ru/articles/42/' "$url/api/v1/articles")
[[ $report == *'"added":1'* ]]
before=$("${compose[@]}" ps -q afterlink)
"${run_make[@]}" docker-up
[[ $("${compose[@]}" ps -q afterlink) != "$before" ]]
status=$("${run_make[@]}" -s --no-print-directory docker-status)
[[ $status == 'articles=1 '* && $status == *' jobs=0 '* && $status == *' attempts=0 '* ]]
"${run_make[@]}" docker-search-rebuild docker-search-update docker-search-status
"${run_make[@]}" docker-stop
if "${run_make[@]}" docker-check >/dev/null 2>&1; then
  echo 'Проверка остановленного сервера должна завершиться ошибкой' >&2
  exit 1
fi
# Холодная копия синтетической библиотеки, включая старый индекс.
"${compose[@]}" run --rm -T --entrypoint tar afterlink -C /library -cf - . | tar -xf - -C "$source_dir"
mkdir -m 700 "$source_dir/objects/example"
printf 'test\n' >"$source_dir/objects/example/file"
chmod 600 "$source_dir/objects/example/file"
printf 'volumes:\n  library:\n    name: %s_import\n' "$project" >"$override"
import_make=(make COMPOSE_FILE="compose.sqlite.yaml:$override" COMPOSE_PROJECT_NAME="$project")
"${import_make[@]}" docker-import IMPORT_DIR="$source_dir"
if "${import_make[@]}" docker-import IMPORT_DIR="$source_dir"; then
  echo 'Повторный импорт в занятый том должен завершиться ошибкой' >&2
  exit 1
fi
"${import_make[@]}" docker-up
[[ $("${app[@]}" stat -c '%u:%a:%s' /library/objects/example/file) == 65532:600:5 ]]
[[ $("${import_make[@]}" -s --no-print-directory docker-status) == 'articles=1 '* ]]
# Ручной HTML без иллюстраций: проверяем отдельный процесс без GET издателя.
card="$url/articles/a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"
page=$("${app[@]}" wget -S -O- "$card" 2>&1)
[[ $page =~ afterlink_session=[0-9a-f]{64} ]]
cookie=${BASH_REMATCH[0]}
[[ $page =~ name=\"csrf\"\ value=\"([0-9a-f]{64})\" ]]
{
  printf '%s\r\n' '--fixture' 'Content-Disposition: form-data; name="csrf"' '' "${BASH_REMATCH[1]}" \
    '--fixture' 'Content-Disposition: form-data; name="file"; filename="article42.html"' 'Content-Type: text/html' ''
  printf '%s\r\n' "$(<tests/smoke/testdata/article42.html)" '--fixture--'
} >"$source_dir/body"
reply=$({
  printf '%s\r\n' "POST ${card#"$url"}/html HTTP/1.1" "Host: ${url#http://}" "Cookie: $cookie" \
    'Content-Type: multipart/form-data; boundary=fixture' "Content-Length: $(wc -c <"$source_dir/body")" 'Connection: close' ''
  dd if="$source_dir/body" 2>/dev/null
} | "${app[@]}" nc -w 5 127.0.0.1 "$AFTERLINK_PORT")
[[ $reply == 'HTTP/1.1 303 '* ]]
[[ $("${import_make[@]}" -s --no-print-directory docker-status) == *' queued=1 '* ]]
server=$("${compose[@]}" -f "$override" ps -q afterlink)
# Без override в этом же проекте остался другой, тоже исправный том.
if "${run_make[@]}" docker-worker-up >"$source_dir/wrong-volume" 2>&1; then
  echo 'Запустился обработчик другой библиотеки' >&2
  exit 1
fi
grep -q 'разные тома' "$source_dir/wrong-volume"
[[ -z $("${compose[@]}" ps -q worker) ]]
"${import_make[@]}" docker-worker-up
[[ $("${compose[@]}" -f "$override" ps -q afterlink) == "$server" ]]
for _ in {1..20}; do
  status=$("${import_make[@]}" -s --no-print-directory docker-status)
  [[ $status == *' succeeded=1 '* ]] && break
  sleep 0.5
done
[[ $status == *' succeeded=1 '* && $status == *' attempts=0 '* ]]
[[ $("${app[@]}" wget -qO- "$card/read") == *'свежесть данных'* ]]
"${import_make[@]}" docker-worker-stop docker-check
if "${import_make[@]}" docker-worker-check >/dev/null 2>&1; then
  echo 'Проверка остановленного обработчика должна завершиться ошибкой' >&2
  exit 1
fi
"${import_make[@]}" WORKER=1 docker-up docker-worker-check docker-stop
copy="$(cd "$source_dir" && pwd -P)/closed"
"${import_make[@]}" OFFLINE=1 COPY_DIR="$copy" docker-sqlite-copy
[[ -s $copy/sqlite-images.tar && -s $copy/restored/search.sqlite3 && -s $copy/articles.txt ]]
"${import_make[@]}" docker-rm
[[ -z $("${compose[@]}" -f "$override" --profile worker ps -aq worker afterlink) ]]
echo 'Afterlink: HTTP, Host, CSRF, добавление, пересоздание, импорт, отдельный обработчик и остановка проверены'
