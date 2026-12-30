#!/usr/bin/env bash
# Вызывается из slice.sh после создания собственных временных служб.
set +x
set -euo pipefail
work=$1 pg=$2 s3=$3
[[ $PGDATABASE == afterlink_slice && $S3_BUCKET == afterlink-slice && $PGPORT != 15432 ]] || exit 1
COMPOSE_PROJECT_NAME="afterlink-run-$(openssl rand -hex 8)"
export COMPOSE_PROJECT_NAME COMPOSE_FILE=compose.yaml COMPOSE_DISABLE_ENV_FILE=1
export AFTERLINK_RUN_SMOKE="$work/$COMPOSE_PROJECT_NAME" SMOKE_PG_PORT="$PGPORT" SMOKE_S3_PORT="${AWS_ENDPOINT_URL_S3##*:}"
export AL_STAND="$COMPOSE_PROJECT_NAME" AL_LABEL="$COMPOSE_PROJECT_NAME" AL_STATE="$AFTERLINK_RUN_SMOKE/stand-04"
export AL_PG_PORT="$SMOKE_PG_PORT" AL_S3_PORT="$SMOKE_S3_PORT"
mkdir -p "$AL_STATE"
ports=$(node --input-type=module <<'JS'
import { createServer } from 'node:net'
import { once } from 'node:events'
const sockets = [createServer(), createServer()]
for (const s of sockets) await once(s.listen(0, '127.0.0.1'), 'listening')
console.log(sockets.map(s => s.address().port).join(' '))
for (const s of sockets) s.close()
JS
)
read -r AFTERLINK_PORT AFTERLINK_API_PORT <<<"$ports"
export AFTERLINK_PORT AFTERLINK_API_PORT SPLIT_UI=1 AFTERLINK_CONFIG_DIR="$work"
export AFTERLINK_INSTALLATION='' AFTERLINK_UI=installed
unset MAKEFLAGS MFLAGS MAKEOVERRIDES GNUMAKEFLAGS TAIL SINCE FOLLOW
export COMPOSE_PROFILES=ui AFTERLINK_LOG_FORMAT=json AFTERLINK_LOG_LEVEL=debug
logs=(make --no-print-directory docker-backend-logs SINCE=15m TAIL=500)
sql=(docker exec "$pg" psql -XAtq -v ON_ERROR_STOP=1 -U afterlink -d afterlink_slice)
umask 077
for field in PGHOST PGPORT PGDATABASE PGUSER PGPASSWORD AWS_ENDPOINT_URL_S3 AWS_REGION AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY S3_BUCKET; do
  printf '%s=%s\n' "$field" "${!field}"
done >"$work/client.env"
touch "$AL_STATE/pg.env" "$AL_STATE/s3.env"
trap 'docker compose --profile ui rm -sf worker ui afterlink >/dev/null; docker image rm "$COMPOSE_PROJECT_NAME-pgapp:local" "$COMPOSE_PROJECT_NAME-pgapp-uiapi:local" "$COMPOSE_PROJECT_NAME-ui:local" >/dev/null 2>&1 || :' EXIT
if make docker-config AFTERLINK_API_PORT="$AFTERLINK_PORT" >"$work/refusal" 2>&1 || ! grep -Fq 'Порты UI и API' "$work/refusal"; then
  echo 'Не подтверждён отказ при совпадении портов' >&2
  exit 1
fi
make docker-config docker-build
[[ $(docker compose run --rm --no-deps -T afterlink --version) == *pgapp* ]] || { echo 'В образе не PostgreSQL' >&2; exit 1; }
if docker compose run --rm --no-deps -T afterlink status; then echo 'Неявный init' >&2; exit 1; fi
docker compose run --rm --no-deps -T afterlink init
# Хранилища уже запущены slice.sh, не стартовать постоянные службы.
make docker-app-up
app=(docker compose exec -T afterlink)
url="http://127.0.0.1:$AFTERLINK_PORT"
[[ $("${app[@]}" id -u) != 0 ]]
[[ -z $(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/library"}}legacy{{end}}{{end}}' "$(docker compose ps -q afterlink)") ]]
make docker-pages docker-reactions-check
ui=(docker compose exec -T ui)
"${ui[@]}" sh -ec 'test "$(id -u)" != 0 && ! command -v node && ! env | grep -Eq "^(PG|AWS_|S3_|AFTERLINK_DELETE_)"'
http=(curl -qsS --noproxy '*' --max-time 5)
[[ $("${http[@]}" -o /dev/null -w '%{http_code}' -H 'Host: bad.invalid' -H "X-Forwarded-Host: 127.0.0.1:$AFTERLINK_PORT" "$url/healthz") == 400 ]]
reply=$("${app[@]}" wget -qO- --header='Content-Type: text/uri-list' --post-data='https://habr.com/ru/articles/42/' "$url/api/v1/articles")
[[ $reply == *'"added":1'* ]]
report=$(make -s --no-print-directory docker-status)
grep -Fxq '  • Заданий: 0, попыток: 0' <<<"$report"
card="$url/articles/a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52"
page=$("${app[@]}" wget -S -O- "$url/api/ui/v1/bootstrap" 2>&1)
[[ $page =~ afterlink_session=[0-9a-f]{64} ]]
cookie=${BASH_REMATCH[0]}
[[ $page =~ \"csrf\":\"([0-9a-f]{64})\" ]]
if ! SMOKE_COOKIE="$cookie" SMOKE_TOKEN="${BASH_REMATCH[1]}" node tests/docker/ui-api.mjs >/dev/null 2>&1; then
  echo 'Не прошла проверка UI API, загрузки HTML и постановки пересборки' >&2
  exit 1
fi
# До завершения пересборки индекс может быть актуален для предыдущего снимка.
for _ in {1..40}; do
  rebuilt=$("${sql[@]}" -F ' ' -c 'SELECT j.job_no,s.id,j.expected_snapshot_id,o.event_id
    FROM public.jobs j JOIN public.snapshots s USING(operation_id)
    JOIN public.articles a ON a.current_snapshot_id=s.id
    JOIN public.search_documents d ON d.snapshot_id=s.id
    JOIN public.outbox o ON o.snapshot_id=s.id
    WHERE j.rebuild AND j.finished_at IS NOT NULL AND j.failure IS NULL AND NOT j.cancelled
      AND j.attempts=0 AND o.delivered_at IS NOT NULL
      AND NOT EXISTS (SELECT FROM public.outbox WHERE delivered_at IS NULL)')
  [[ -n $rebuilt ]] && break
  sleep 0.5
done
[[ -n $rebuilt ]] || { echo 'Не завершены пересборка и индексация нового снимка' >&2; exit 1; }
read -r job snapshot uploaded event <<<"$rebuilt"
report=$(make -s --no-print-directory docker-search-status)
[[ $report == *' indexed=1 lag=0 '* && $report == *' outbox_pending=0 '* ]] || exit 1
[[ $("${app[@]}" wget -qO- "$url/api/ui/v1${card#"$url"}/read") == *'свежесть данных'* ]]
"${logs[@]}" | node tests/docker/backend-logs.mjs postgres rebuild "$job" "$snapshot" "$uploaded" "$event"
[[ $("${sql[@]}" -c "SELECT count(*) FROM pg_stat_activity WHERE application_name='afterlink-worker'") == 3 ]]
check_browser() {
  local bootstrap session
  bootstrap=$("${app[@]}" wget -S -O- "$url/api/ui/v1/bootstrap" 2>&1)
  [[ $bootstrap =~ afterlink_session=[0-9a-f]{64} ]]
  session=${BASH_REMATCH[0]}
  [[ $bootstrap =~ \"csrf\":\"([0-9a-f]{64})\" ]]
  SMOKE_COOKIE="$session" SMOKE_TOKEN="${BASH_REMATCH[1]}" SMOKE_ARTICLE="${card#"$url"}" node tests/e2e/spa-nginx.mjs
}
make docker-worker-stop docker-check
check_browser
printf 'services:\n  worker:\n    environment:\n      PGPORT: "15432"\n' >"$work/wrong.yaml"
if make COMPOSE_FILE="compose.yaml:$work/wrong.yaml" docker-worker-start >"$work/refusal" 2>&1 ||
  ! grep -Fq 'Разные образы или настройки' "$work/refusal" || [[ -n $(docker compose ps -q worker) ]]; then
  echo 'Не подтверждён отказ до старта обработчика с другими настройками' >&2
  exit 1
fi
refuse_worker() {
  if make docker-worker-start >"$work/refusal" 2>&1 || ! grep -Fq "$1" "$work/refusal" || [[ -n $(docker compose ps -q worker) ]]; then
    echo "Не подтверждён отказ: $1" >&2
    exit 1
  fi
}
# Остановленный API не влияет на собственную готовность статики.
docker compose stop afterlink
"${http[@]}" -fo /dev/null "$url/catalog"
[[ $("${http[@]}" -o /dev/null -w '%{http_code}' "$url/healthz") == 502 ]]
[[ $("${http[@]}" -o /dev/null -w '%{http_code}' -H 'Host: bad.invalid' "$url/healthz") == 400 ]]
refuse_worker 'Afterlink не готов'
make docker-api-up
# Подменяем только временный Nginx: нет статики, неверный upstream, фиктивный успех.
for fault in assets upstream html version; do
  case $fault in
    assets) sed 's@try_files .*uri =404;@return 404;@' frontend/nginx.conf.template >"$work/nginx.conf"; reason='Ресурс UI' ;;
    upstream) sed 's@proxy_pass .*;@proxy_pass http://unix:/tmp/missing.sock;@' frontend/nginx.conf.template >"$work/nginx.conf"; reason='Прокси UI' ;;
    html) sed 's@server {@server { location = /healthz { return 200 "<html></html>"; }@' frontend/nginx.conf.template >"$work/nginx.conf"; reason='Неожиданный ответ прокси' ;;
    version) sed "s@server {@server { location = /api/ui/v1/bootstrap { default_type application/json; return 200 '{\"version\":2}'; }@" frontend/nginx.conf.template >"$work/nginx.conf"; reason='Несовместимая версия API' ;;
  esac
  chmod 644 "$work/nginx.conf"
  printf 'services:\n  ui:\n    volumes:\n      - "%s/nginx.conf:/etc/nginx/nginx.conf.template:ro"\n' "$work" >"$work/fault.yaml"
  make COMPOSE_FILE="compose.yaml:$work/fault.yaml" docker-ui-up
  refuse_worker "$reason"
done
# Проверяем обход при перезапуске без сети: невалидный URL отклоняется до GET.
"${sql[@]}" -c "WITH added AS (
  INSERT INTO public.feeds(host,url_digest,url,next_poll_at)
  VALUES ('invalid.example',repeat('a',64),'invalid-a',1),
         ('invalid.example',repeat('b',64),'invalid-b',0),
         ('invalid.example',repeat('c',64),'invalid-c',9223372036854775807)
  RETURNING feed_id,url)
  INSERT INTO public.subscriptions(feed_id,state,enabled_at)
  SELECT feed_id,CASE WHEN url='invalid-b' THEN 'paused' ELSE 'priming' END,
         CASE WHEN url!='invalid-b' THEN 1 END FROM added"
make docker-app-up
[[ $("${app[@]}" wget -qO- "$url/api/ui/v1${card#"$url"}/read") == *'свежесть данных'* ]]
for _ in {1..20}; do
  blocked=$("${sql[@]}" -c "SELECT feed_id FROM public.feeds WHERE url='invalid-a' AND blocked_reason IS NOT NULL")
  [[ -n $blocked ]] && break
  sleep 0.25
done
[[ -n $blocked ]] || { echo 'Обработчик не проверил просроченную ленту при запуске' >&2; exit 1; }
"${logs[@]}" | node tests/docker/backend-logs.mjs postgres feed "$blocked"
make docker-verify docker-app-stop
# Отдельные права только у сервера, основная пара реквизитов и образ остаются общими.
AFTERLINK_DELETE_ID=$(openssl rand -hex 10)
AFTERLINK_DELETE_SECRET=$(openssl rand -hex 20)
export AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
{ cat ops/offline.sql && cat ops/deletion.sql; } | docker exec -i "$pg" psql -Xq -U afterlink -d afterlink_slice -v ON_ERROR_STOP=1 -1 -f -
"${sql[@]}" -c "INSERT INTO public.article_cleanup(seq,article_id,object_keys)
  SELECT max(seq)+1,repeat('f',64),'{}' FROM public.articles"
docker exec -i -e AFTERLINK_DELETE_ID -e AFTERLINK_DELETE_SECRET "$s3" sh -es -- afterlink-slice <ops/deletion-policy.sh >/dev/null 2>&1
printf 'AFTERLINK_DELETE_ID=%s\nAFTERLINK_DELETE_SECRET=%s\n' "$AFTERLINK_DELETE_ID" "$AFTERLINK_DELETE_SECRET" >"$work/delete.env"
unset AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
make docker-app-up
[[ $("${sql[@]}" -c "SELECT count(*) FROM pg_stat_activity WHERE application_name='afterlink-worker'") == 3 ]]
docker compose exec -T worker sh -ec 'test -z "${AFTERLINK_DELETE_ID-}${AFTERLINK_DELETE_SECRET-}"'
[[ $("${app[@]}" wget -qO- "$url/api/ui/v1/bootstrap") == *'"deleteArticle":true'* ]]
"${ui[@]}" sh -ec '! env | grep -Eq "^(PG|AWS_|S3_|AFTERLINK_DELETE_)"'
[[ $("${sql[@]}" -c 'SELECT array_agg(error_count ORDER BY feed_id) FROM public.feeds') == '{1,0,0}' ]] || exit 1
"${logs[@]}" | node tests/docker/backend-logs.mjs postgres cleanup
check_browser
# Откат приложения без восстановления данных, затем возврат к раздельной поставке.
make SPLIT_UI=0 AFTERLINK_LOG_FORMAT=text AFTERLINK_LOG_LEVEL=info docker-app-up docker-pages
[[ -z $(docker compose ps -q ui) ]]
report=$(make -s --no-print-directory docker-status AFTERLINK_PORT=18000)
grep -Fxq "Afterlink: $url/" <<<"$report"
grep -Fxq '  • Подписок: 3, активных: 0, на паузе: 1, в архиве: 0' <<<"$report"
grep -Fxq '    Ждут первой проверки: 2, опрос заблокирован: 1' <<<"$report"
[[ $("${app[@]}" wget -qO- "$card") == *'id="delete-article"'* ]]
[[ $("${app[@]}" wget -qO- "$card/read") == *'свежесть данных'* ]]
"${logs[@]}" SPLIT_UI=0 | node tests/docker/backend-logs.mjs postgres text "$snapshot"
make docker-app-up docker-pages
[[ $("${sql[@]}" -c "SELECT count(*) FROM pg_stat_activity WHERE application_name='afterlink-worker'") == 3 ]]
make docker-app-stop
echo 'Compose: общий PostgreSQL, RustFS, HTTP, обработчик, индекс и повторный запуск проверены'
