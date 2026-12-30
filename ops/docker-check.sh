#!/usr/bin/env bash
set +x
set -euo pipefail
fail() { echo "$*" >&2; exit 1; }
compose=(docker compose --profile ui)
http=(curl -qsS --noproxy '*' --max-time 5)
healthy() { [[ $("${compose[@]}" ps --format '{{.Health}}' "$1") == healthy ]]; }
health() {
  local result
  result=$("${http[@]}" -f -w ' %{http_code} %{content_type}' "$1/healthz") || fail "$2: /healthz недоступен"
  [[ $result == '{"status":"ok"} 200 application/json'* ]] || fail "Неожиданный ответ $3 /healthz"
}

if [[ $1 != docker-status ]]; then
  healthy afterlink || fail 'Afterlink не готов. См. make docker-logs'
fi
id=$("${compose[@]}" ps -q afterlink)
[[ -n $id ]] || fail 'Afterlink не запущен. Сводка библиотеки недоступна.'
args=$(docker inspect --format '{{join .Args " "}}' "$id")
port=${args##*--port }
[[ $port =~ ^[0-9]+$ ]] || fail 'Не удалось определить порт Afterlink'
public=$(docker exec "$id" sh -c 'echo "${AFTERLINK_UI_PORT:-}"')
if [[ -n $public ]]; then
  [[ $public =~ ^[0-9]+$ && $public != "$port" ]] || fail 'Порты UI и API должны различаться'
fi
url="http://127.0.0.1:${public:-$port}"
if [[ $1 == docker-status ]]; then
  echo "Afterlink: $url/"
  if [[ -n $public ]]; then echo "API: http://127.0.0.1:$port/"; fi
  exit 0
fi
services=(afterlink)
if [[ -n $public ]]; then
  services+=(ui)
  healthy ui || fail 'UI не готов. См. make docker-logs'
  ports=$("${compose[@]}" exec -T ui sh -c 'echo "$AFTERLINK_PORT:$AFTERLINK_API_PORT"')
  [[ $ports == "$public:$port" ]] || fail 'Прокси UI: порты не совпадают с настройками API'
fi
"${compose[@]}" ps -a "${services[@]}"
"${compose[@]}" images "${services[@]}"
health "http://127.0.0.1:$port" Afterlink API
if [[ -n $public ]]; then
  health "$url" 'Прокси UI' прокси
  bootstrap=$("${http[@]}" -f "$url/api/ui/v1/bootstrap") || fail 'Не отвечает браузерный API'
  [[ $bootstrap == *'"version":1,'* || $bootstrap == *'"version":1}'* ]] || fail 'Несовместимая версия API'
  index=$("${http[@]}" -f "$url/index.html") || fail 'Нет оболочки UI'
  assets=$(grep -Eo '(src|href)="/assets/[^" ]+"' <<<"$index" | cut -d '"' -f 2) || fail 'Нет ресурсов в index.html'
  [[ $assets == *.js* && $assets == *.css* ]] || fail 'Нет скрипта или стилей UI'
  while read -r asset; do
    result=$("${http[@]}" -o /dev/null -w '%{http_code} %{content_type}' "$url$asset")
    [[ $result == '200 '* && $result != *text/html* ]] || fail "Ресурс UI недоступен: $asset"
  done <<<"$assets"
  [[ $("${http[@]}" -o /dev/null -w '%{http_code}' "$url/assets/missing.js") == 404 ]] || fail 'Нет 404 для отсутствующего ресурса'
fi

if [[ ${AFTERLINK_STARTING:-} != 1 ]]; then echo "Afterlink: $url/"; fi
if [[ $1 == docker-article-status || $1 == docker-article-retry ]]; then
  [[ ${ARTICLE_ID:-} =~ ^[0-9a-f]{64}$ ]] || fail 'Укажите ARTICLE_ID из адреса карточки'
  article="$url/api/ui/v1/articles/$ARTICLE_ID"
  if [[ $1 == docker-article-retry ]]; then
    [[ ${FAILED_JOB_ID:-} =~ ^[1-9][0-9]*$ ]] || fail 'Укажите FAILED_JOB_ID из Latest.ID'
    form=$("${http[@]}" -f "$article" | jq -er --arg id "$ARTICLE_ID" --arg job "$FAILED_JOB_ID" '
      .data | select(.ID == $id and .Current == null and .CanRetry and .RetryID == $job and
        .Latest.ID == $job and .Latest.State == "failed" and (.Latest.ResumeUpload | not)) |
      "mode=retry&snapshot_id=0&failed_job_id=\($job)" + (if .RequiresSeq then "&seq=\(.Seq | @uri)" else "" end)') ||
      fail 'Проверьте карточку: нужен доступный повтор последнего задания без снимка'
    session=$("${http[@]}" -fi "$url/api/ui/v1/bootstrap")
    cookie=$(awk -F';' 'tolower($1) ~ /^set-cookie: afterlink_session=/ {print substr($1, 13)}' <<<"$session")
    csrf=$(jq -er '.csrf | select(. != "")' <<<"${session#*$'\r\n\r\n'}")
    [[ -n $cookie && -n $csrf ]] || fail 'Нет сессии Afterlink'
    printf 'Cookie: %s\nX-CSRF-Token: %s\n' "$cookie" "$csrf" |
      "${http[@]}" -f -H @- -H "Origin: $url" -H 'Sec-Fetch-Site: same-origin' -d "$form" "$article/jobs" |
      jq -e '.target != null' >/dev/null || fail 'Проверьте docker-article-status перед повтором'
    echo 'Повтор отправлен'
    exit 0
  fi
  "${http[@]}" -f "$article" | jq -e --arg id "$ARTICLE_ID" '
    .data | select(.ID == $id) | {Site: .Meta.Site, Path: (.Original | sub("^https://[^/]+"; "") | split("?")[0]),
    HasQuery: (.Original | contains("?")), CheckedAt, CheckError, UnavailableSince, Snapshot: .Current.ID,
    Latest, CanRetry, CanRefresh, CanUpload}'
elif [[ $1 == docker-pages ]]; then
  for path in / /catalog '/catalog?missing=1' /collection /sources '/sources?state=retired' /inbox /processing /search; do
    if [[ -n $public ]]; then
      page=$("${http[@]}" -f "$url$path")
      [[ $page == "$index" ]] || fail "Нет оболочки UI: $path"
    else
      "${http[@]}" -f -o /dev/null "$url$path"
    fi
    echo "OK: $path"
  done
  if [[ -n $public && $bootstrap == *'"deleteFeed":true'* ]] && command -v jq >/dev/null; then
    archive=$("${http[@]}" -f "$url/api/ui/v1/sources?state=retired")
    feed=$(jq -er 'if .data.Archived == 0 then "empty" else .data.Feeds[0].ID end' <<<"$archive")
    if [[ $feed != empty ]]; then
      [[ $feed =~ ^[1-9][0-9]*$ ]] || fail 'Некорректный номер подписки'
      "${http[@]}" -f "$url/api/ui/v1/feeds/$feed/delete" | jq -e --arg id "$feed" '
        .screen == "feed_delete" and (.data | .ID == $id and (.Token | length > 0) and
        .Total == .Removed + .Shared + .KeptArticle + .KeptSkipped + .KeptReaction)' >/dev/null || fail 'Не получен расчёт удаления'
      echo 'OK: предпросмотр удаления из архива без записи'
    fi
  fi
  if [[ -z $public ]]; then
    for path in /static/ui.js /static/css/base.css /static/assets/icons.svg /static/assets/fonts/onest-cyrillic-400-normal.woff2; do
      "${http[@]}" -f -o /dev/null "$url$path"
    done
  fi
elif [[ $1 == docker-reactions-check ]]; then
  path='/inbox?state=all&reaction=like'
  if [[ -n $public ]]; then
    page=$("${http[@]}" -f "$url/api/ui/v1$path")
    [[ $bootstrap == *'"reactions":true'* && $page == *'"screen":"inbox"'* && $page == *'"Reaction":"like"'* ]] || fail 'Фильтр отметок не подтверждён'
  else
    page=$("${http[@]}" -f "$url$path")
    [[ $page == *'<select id="reaction"'*'<option value="like" selected'* ]] || fail 'Фильтр отметок не подтверждён'
  fi
  echo 'OK: фильтр отметок'
fi
