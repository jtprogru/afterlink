#!/usr/bin/env bash
# Отдельный проект и том: не используем ни основную библиотеку, ни стенд хранилищ.
set +x
set -euo pipefail
cd "$(dirname "$0")/../.."
project="afterlink-smoke-$(openssl rand -hex 6)"
export AFTERLINK_PORT=$((20000 + RANDOM))
url="http://127.0.0.1:$AFTERLINK_PORT"
: "${1:?Используйте make docker-smoke}"
compose=("$@" -f compose.sqlite.yaml -p "$project")
run_make=(make COMPOSE_FILE=compose.sqlite.yaml COMPOSE_PROJECT_NAME="$project")
unset MAKEFLAGS MFLAGS MAKEOVERRIDES GNUMAKEFLAGS COMPOSE_PROFILES WORKER TAIL SINCE FOLLOW
export AFTERLINK_LOG_FORMAT=json AFTERLINK_LOG_LEVEL=debug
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
# TAIL=1 — по одной строке JSON от каждого существующего контейнера, без оформления Compose.
check_log_tail() {
  node -e '
    try {
      const lines = require("node:fs").readFileSync(0, "utf8").trimEnd().split("\n")
      const commands = lines.map(line => JSON.parse(line).command).sort()
      require("node:assert/strict").deepEqual(commands, process.argv.slice(1))
    } catch { console.error("Неожиданный вывод docker-backend-logs"); process.exit(1) }
  ' "$@"
}
logs=("${run_make[@]}" --no-print-directory docker-backend-logs)
"${logs[@]}" WORKER=1 TAIL=1 SINCE=15m | check_log_tail serve
[[ -z $("${compose[@]}" --profile worker ps -aq worker) ]] || exit 1
for invalid in TAIL=-1 TAIL= SINCE=1d 'SINCE=1m --tail=5' FOLLOW=2; do
  if "${logs[@]}" "$invalid" >"$source_dir/out" 2>"$source_dir/err"; then
    echo "Не отклонён параметр $invalid" >&2
    exit 1
  fi
  [[ ! -s $source_dir/out ]] || exit 1
  grep -q "${invalid%%=*}" "$source_dir/err"
done
rm "$source_dir/out" "$source_dir/err"
# Отдельная группа процессов для Ctrl+C; не ждём зависшего просмотра бессрочно.
node - "${logs[@]}" FOLLOW=1 TAIL=1 <<'JS' | check_log_tail serve
const { spawn } = require('node:child_process')
const child = spawn(process.argv[2], process.argv.slice(3), { detached: true, stdio: ['ignore', 'pipe', 'ignore'] })
let interrupted = false
const deadline = setTimeout(() => {
  process.kill(-child.pid, 'SIGKILL')
  process.exitCode = 1
}, 10000)
child.stdout.pipe(process.stdout)
child.stdout.once('data', () => setTimeout(() => {
  if (child.exitCode === null && child.signalCode === null) {
    interrupted = true
    process.kill(-child.pid, 'SIGINT')
  }
}, 500))
child.on('close', () => {
  clearTimeout(deadline)
  if (!interrupted) process.exitCode = 1
})
JS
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
"${logs[@]}" SINCE=15m TAIL=500 | node tests/docker/backend-logs.mjs sqlite add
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
[[ $page =~ afterlink_session=[0-9a-f]{64} ]] || { echo 'Нет сессии' >&2; exit 1; }
cookie=${BASH_REMATCH[0]}
[[ $page =~ name=\"csrf\"\ value=\"([0-9a-f]{64})\" ]] || { echo 'Нет CSRF' >&2; exit 1; }
{
  printf '%s\r\n' '--fixture' 'Content-Disposition: form-data; name="csrf"' '' "${BASH_REMATCH[1]}" \
    '--fixture' 'Content-Disposition: form-data; name="file"; filename="article42.html"' 'Content-Type: text/html' ''
  printf '%s\r\n' "$(<tests/smoke/testdata/article42.html)" '--fixture--'
} >"$source_dir/body"
# nc закрывает запись при EOF, и Go отменяет запрос ещё до фиксации задания.
reply=$("${app[@]}" wget -S -O /dev/null --header="Cookie: $cookie" \
  --header='Content-Type: multipart/form-data; boundary=fixture' \
  --post-data="$(<"$source_dir/body")"$'\n' "$card/html" 2>&1) || :
# BusyBox wget может завершиться ошибкой при переходе после успешного POST.
if [[ $reply != *'HTTP/1.1 303 '* ]]; then
  echo 'Загрузка HTML: ожидался 303' >&2
  grep -Eo 'HTTP/1\.[01] [0-9]{3}' <<<"$reply" >&2 || :
  exit 1
fi
[[ $("${import_make[@]}" -s --no-print-directory docker-status) == *' queued=1 '* ]] || { echo 'Задание не создано' >&2; exit 1; }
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
[[ $status == *' succeeded=1 '* && $status == *' attempts=0 '* ]] || { echo 'Ожидалась локальная публикация без GET' >&2; exit 1; }
ids=$("${app[@]}" wget -qO- "$url/api/ui/v1${card#"$url"}" | node -e '
  const body = require("node:fs").readFileSync(0, "utf8")
  let card
  try { card = JSON.parse(body).data }
  catch { console.error("Ожидался JSON карточки, байт:", body.length); process.exit(1) }
  if (!card?.Latest?.ID || !card?.Current?.ID) {
    console.error("Карточка, задание, снимок:", !!card, !!card?.Latest, !!card?.Current)
    process.exit(1)
  }
  console.log(card.Latest.ID, card.Current.ID)
')
read -r job snapshot <<<"$ids"
[[ $("${app[@]}" wget -qO- "$card/read") == *'свежесть данных'* ]]
"${import_make[@]}" docker-worker-stop docker-check
logs=("${import_make[@]}" --no-print-directory docker-backend-logs)
"${logs[@]}" TAIL=1 | check_log_tail serve worker
"${logs[@]}" SINCE=15m TAIL=500 | node tests/docker/backend-logs.mjs sqlite upload "$job" "$snapshot"
[[ -z $("${compose[@]}" --profile worker ps -q worker) ]] || exit 1
if "${import_make[@]}" docker-worker-check >/dev/null 2>&1; then
  echo 'Проверка остановленного обработчика должна завершиться ошибкой' >&2
  exit 1
fi
export AFTERLINK_LOG_FORMAT=text AFTERLINK_LOG_LEVEL=info
"${import_make[@]}" WORKER=1 docker-up docker-worker-check
"${app[@]}" wget -qO /dev/null "$url/static/style.css"
[[ $("${app[@]}" wget -qO- "$card/read") == *'свежесть данных'* ]]
"${import_make[@]}" docker-stop
"${logs[@]}" SINCE=15m TAIL=500 | node tests/docker/backend-logs.mjs sqlite text "$snapshot"
copy="$(cd "$source_dir" && pwd -P)/closed"
"${import_make[@]}" OFFLINE=1 COPY_DIR="$copy" docker-sqlite-copy
[[ -s $copy/sqlite-images.tar && -s $copy/restored/search.sqlite3 && -s $copy/articles.txt ]]
"${import_make[@]}" docker-rm
[[ -z $("${compose[@]}" -f "$override" --profile worker ps -aq worker afterlink) ]]
echo 'Afterlink: HTTP, Host, CSRF, добавление, пересоздание, импорт, отдельный обработчик и остановка проверены'
