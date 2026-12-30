#!/usr/bin/env bash
# Только случайный проект. Не используем имена, настройки и порты постоянной установки.
set +x
set -euo pipefail
umask 077
unset MAKEFLAGS MFLAGS MAKEOVERRIDES GNUMAKEFLAGS COMPOSE_PROJECT_NAME COMPOSE_FILE COMPOSE_ENV_FILES COMPOSE_PROFILES AFTERLINK_INSTALLATION AFTERLINK_CONFIG_DIR
unset "${!PG@}" "${!AWS_@}" S3_BUCKET AFTERLINK_UI AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
project=afterlink-run-$(openssl rand -hex 8)
[[ $project =~ ^afterlink-run-[0-9a-f]{16}$ ]] || exit 1
work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
export AFTERLINK_RUN_SMOKE="$work/$project"
mkdir "$AFTERLINK_RUN_SMOKE"
ports=$(node --input-type=module <<'JS'
import { createServer } from 'node:net'
import { once } from 'node:events'
const sockets = Array.from({length: 4}, () => createServer())
for (const s of sockets) await once(s.listen(0, '127.0.0.1'), 'listening')
console.log(sockets.map(s => s.address().port).join(' '))
for (const s of sockets) s.close()
JS
)
read -r AFTERLINK_PORT AFTERLINK_API_PORT SMOKE_PG_PORT SMOKE_S3_PORT <<<"$ports"
export AFTERLINK_PORT AFTERLINK_API_PORT SMOKE_PG_PORT SMOKE_S3_PORT
for port in $ports; do [[ $port -gt 20000 ]] || exit 1; done
containers() { docker ps "$@" --filter "label=com.docker.compose.project=$project"; }
remove_clients_and_storage() {
  local id ids
  ids=$(containers -aq)
  for id in $ids; do docker rm -f "$id" >/dev/null; done
}
owned() { [[ $(docker "$1" inspect -f '{{index .Labels "afterlink.stand"}}' "$2" 2>/dev/null) == "$project" ]]; }
cleanup() {
  remove_clients_and_storage
  for service in pg s3; do
    name=$project-v12-$service
    if owned volume "$name"; then docker volume rm "$name" >/dev/null; fi
  done
  if owned network "$project"; then docker network rm "$project" >/dev/null; fi
  docker image rm "$project-pgapp-uiapi:local" "$project-ui:local" >/dev/null 2>&1 || :
  rm -rf -- "$work"
}
ids=$(containers -aq)
[[ -z $ids ]] || exit 1
trap cleanup EXIT
url=http://127.0.0.1:$AFTERLINK_PORT
start() {
  make run | tee "$work/log"
  grep -Fxq "Afterlink: $url/" "$work/log"
  [[ $(containers --format '{{.Label "com.docker.compose.service"}}' | LC_ALL=C sort | paste -sd, -) == afterlink,pg,s3,ui,worker ]]
  [[ $(docker port "$project-pg" 5432/tcp) == "127.0.0.1:$SMOKE_PG_PORT" ]]
  [[ $(docker port "$project-s3" 9000/tcp) == "127.0.0.1:$SMOKE_S3_PORT" ]]
  [[ $(curl -qfsS --noproxy '*' --max-time 5 "$url/api/ui/v1/bootstrap") == *'"version":1'* ]]
}
sql() { docker exec "$project-pg" psql -XAtq -v ON_ERROR_STOP=1 -U afterlink -d afterlink_slice -c "$1"; }
start
id=$(sql 'SELECT instance_id FROM public.library_meta WHERE ready')
[[ $id =~ ^[0-9a-f]{32}$ ]]
api=$(containers -q --filter label=com.docker.compose.service=afterlink)
reply=$(docker exec "$api" wget -qO- --header='Content-Type: text/uri-list' --post-data='https://habr.com/ru/articles/42/' "$url/api/v1/articles")
[[ $reply == *'"added":1'* ]]
project_make() { COMPOSE_FILE=compose.yaml COMPOSE_PROJECT_NAME="$project" AFTERLINK_CONFIG_DIR="$AFTERLINK_RUN_SMOKE/stand-04" AFTERLINK_INSTALLATION='' make "$@"; }
report=$(project_make docker-status SPLIT_UI=0 AFTERLINK_PORT=18000)
printf '%s\n' "$report"
grep -Fxq "Afterlink: $url/" <<<"$report"
grep -Fxq "API: http://127.0.0.1:$AFTERLINK_API_PORT/" <<<"$report"
for service in afterlink pg s3 ui worker; do grep -Eq "[[:space:]]${service}[[:space:]]" <<<"$report"; done
[[ $report == *'(healthy)'* && $report == *"127.0.0.1:$SMOKE_PG_PORT"* ]]
[[ $report == *'Библиотека и очередь:'$'\n  • Статей: 1,'* && $report != *'articles='* ]]
grep -Fxq '    В очереди: 0, в работе: 0, ждут повтора: 0' <<<"$report"
project_make docker-stop SPLIT_UI=1
if project_make docker-status >"$work/stopped" 2>&1 || ! grep -q 'Exited' "$work/stopped"; then
  echo 'Ожидались состояния остановленных контейнеров и ошибка получения сводки' >&2; exit 1
fi
start
[[ $(sql 'SELECT instance_id FROM public.library_meta WHERE ready') == "$id" && $(sql 'SELECT count(*) FROM public.articles') == 1 ]]
if grep -q 'afterlink init' "$work/log"; then echo 'Повторный init' >&2; exit 1; fi
project_make docker-stop SPLIT_UI=1
remove_clients_and_storage
owned volume "$project-v12-s3"
docker volume rm "$project-v12-s3" >/dev/null
if make run >"$work/refusal" 2>&1 || ! grep -q 'Не подтверждена целостность' "$work/refusal"; then
  echo 'Не подтверждён отказ при потере тома' >&2; exit 1
fi
ids=$(containers -aq)
volumes=$(docker volume ls -q --filter "name=^$project-v12-s3$")
[[ -z $ids && -z $volumes ]]
owned volume "$project-v12-pg"
echo 'make run: пять служб, сохранение ID и статьи после остановки, отказ при потере тома'
