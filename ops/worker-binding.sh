#!/usr/bin/env bash
set +x
set -euo pipefail
# Сравниваем и реквизиты, но не выводим ни их, ни отпечатки.
binding() {
  local id
  id=$(docker compose ps -aq "$1")
  [[ -n $id && $(docker inspect -f '{{.HostConfig.NetworkMode}}' "$id") == host ]]
  docker inspect -f '{{.Image}}{{println}}{{range .Config.Env}}{{println .}}{{end}}' "$id" |
    awk -v service="$1" '/^AFTERLINK_DELETE_(ID|SECRET)=/ {if (service != "afterlink") exit 1; next} {print}' |
    LC_ALL=C sort | shasum -a 256
}
web=$(binding afterlink)
worker=$(binding worker)
[[ $web == "$worker" ]] || { echo 'Разные образы или настройки сервера и обработчика. Проверьте проект и выполните make docker-up.' >&2; exit 1; }
