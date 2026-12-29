#!/usr/bin/env bash
# Одноразовые PostgreSQL и RustFS без подключения к стенду 04.
set +x
set -euo pipefail
cd "$(dirname "$0")/../.."
if (( $# > 1 )) || [[ $# == 1 && ! $1 =~ ^--(failures|restore|preview|web|feeds|feeds-web|feed-poll|feed-load|app|app-web|processing|index|search|migrate|compare|backup|compose|recover|upgrade)$ ]]; then
  echo "Использование: $0 [--failures | --restore | --preview | --web | --feeds | --feeds-web | --feed-poll | --feed-load | --app | --app-web | --processing | --index | --search | --migrate | --compare | --backup | --compose | --recover | --upgrade]" >&2
  exit 2
fi
unset "${!PG@}" "${!AWS_@}" AFTERLINK_INSTALLATION AFTERLINK_UI AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
host=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
[[ $host == unix:///* ]] || { echo 'Нужен локальный Docker' >&2; exit 1; }
unset DOCKER_CONTEXT
export DOCKER_HOST="$host"
images=$(make -s --no-print-directory docker-storage-images)
pg_image=$(grep '^postgres@sha256:' <<<"$images")
s3_image=$(grep '^rustfs/rustfs@sha256:' <<<"$images")

pg='' s3='' work='' preview_pid='' web_pid=''
remove_services() {
  # -v удаляет анонимные тома только этих контейнеров.
  if [[ -n $pg ]]; then docker rm -fv "$pg" ${s3:+"$s3"} >/dev/null; fi
  pg='' s3=''
}
cleanup() {
  trap '' INT TERM HUP
  local pid
  for pid in "$web_pid" "$preview_pid"; do
    if [[ -n $pid ]]; then
      kill "$pid" 2>/dev/null || :
      wait "$pid" 2>/dev/null || :
    fi
  done
  if [[ -n $work ]]; then rm -rf -- "$work"; fi
  remove_services
}
trap cleanup EXIT

wait_services() {
  local deadline=$((SECONDS + 60)) pg_addr s3_addr
  until docker exec "$pg" pg_isready -q -h 127.0.0.1 -U postgres &&
        docker exec "$s3" curl -fs --max-time 3 http://127.0.0.1:9000/health >/dev/null; do
    (( SECONDS < deadline )) || { echo 'PostgreSQL или RustFS не готовы' >&2; exit 1; }
    sleep 1
  done
  # Docker может назначить новые порты при повторном старте.
  pg_addr=$(docker port "$pg" 5432/tcp)
  s3_addr=$(docker port "$s3" 9000/tcp)
  export PGPORT="${pg_addr##*:}" AWS_ENDPOINT_URL_S3="http://$s3_addr"
}

start_services() {
  POSTGRES_PASSWORD=$(openssl rand -hex 24)
  RUSTFS_ACCESS_KEY=$(openssl rand -hex 10)
  RUSTFS_SECRET_KEY=$(openssl rand -hex 20)
  export POSTGRES_PASSWORD RUSTFS_ACCESS_KEY RUSTFS_SECRET_KEY
  pg=$(docker run --pull never --log-driver none -d -p 127.0.0.1::5432 -v /var/lib/postgresql \
    -e POSTGRES_PASSWORD "$pg_image")
  s3=$(docker run --pull never --log-driver none -d -p 127.0.0.1::9000 -v /data \
    -e RUSTFS_ACCESS_KEY -e RUSTFS_SECRET_KEY -e RUSTFS_CONSOLE_ENABLE=false "$s3_image" /data)
  unset POSTGRES_PASSWORD RUSTFS_ACCESS_KEY RUSTFS_SECRET_KEY
  wait_services
  major=$(docker exec "$pg" psql -XqAt -U postgres -c "SELECT current_setting('server_version_num')::int / 10000")
  [[ $major == 19 ]] || { echo "Ожидался PostgreSQL 19, получен $major" >&2; exit 1; }

  PGPASSWORD=$(openssl rand -hex 24)
  if ! docker exec -i "$pg" psql -Xq -U postgres -v ON_ERROR_STOP=1 2>/dev/null <<SQL
CREATE ROLE afterlink LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '$PGPASSWORD';
CREATE DATABASE afterlink_slice OWNER afterlink;
SQL
  then
    echo 'Не удалось создать роль или БД PostgreSQL' >&2
    exit 1
  fi

  AWS_ACCESS_KEY_ID=$(openssl rand -hex 10)
  AWS_SECRET_ACCESS_KEY=$(openssl rand -hex 20)
  export AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY
  if ! docker exec -i -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY "$s3" sh -es >/dev/null 2>&1 <<'SH'
HOME=$(mktemp -d)
export HOME
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY"
rc bucket create local/afterlink-slice
rc bucket create local/afterlink-other
cat >"$HOME/policy.json" <<'JSON'
{"Version":"2012-10-17","Statement":[
  {"Effect":"Allow","Action":["s3:ListBucket","s3:GetBucketLocation"],"Resource":["arn:aws:s3:::afterlink-slice","arn:aws:s3:::afterlink-other"]},
  {"Effect":"Allow","Action":["s3:GetObject","s3:PutObject"],"Resource":["arn:aws:s3:::afterlink-slice/*","arn:aws:s3:::afterlink-other/*"]}
]}
JSON
rc admin policy create local afterlink "$HOME/policy.json"
rc admin user add local "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY"
rc admin policy attach local afterlink --user "$AWS_ACCESS_KEY_ID"
SH
  then
    echo 'Не удалось создать бакеты или настроить доступ RustFS' >&2
    exit 1
  fi

  export PGHOST=127.0.0.1 PGUSER=afterlink PGDATABASE=afterlink_slice PGPASSWORD
  export AWS_REGION=us-east-1 S3_BUCKET=afterlink-slice
}

# go test возвращает успех и при отсутствии подходящего теста или его пропуске.
run_checked() {
  local name=$1
  shift
  go test "$@" -count=1 -tags="${test_tags:-slice}" -v -run "^${name}$" "${test_package:-./internal/postgres}" |
    awk -v name="$name" '{ print } /^--- PASS: / && $3 == name { passed=1 }
      END { if (!passed) { print "Нет подтверждения прохождения " name > "/dev/stderr"; exit 1 } }'
}

# Счётчики cgroup v2 накопительные с момента старта контейнера, память включает кеш.
search_resources() {
  local service id
  for service in pg s3; do
    if [[ $service == pg ]]; then id=$pg; else id=$s3; fi
    docker exec "$id" sh -ec '
      cd /sys/fs/cgroup
      read -r current <memory.current
      read -r peak <memory.peak
      read -r limit <memory.max
      read -r key cpu <cpu.stat
      printf "%s %s current=%s peak=%s max=%s %s=%s\n" "$1" "$2" "$current" "$peak" "$limit" "$key" "$cpu"
    ' sh "$1" "$service"
  done
}

use_reader() {
  PGUSER=afterlink_reader
  PGPASSWORD=$(openssl rand -hex 24)
  if ! docker exec -i "$pg" psql -Xq -U postgres -d afterlink_slice -v ON_ERROR_STOP=1 2>/dev/null <<SQL
CREATE ROLE afterlink_reader LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '$PGPASSWORD';
REVOKE ALL ON DATABASE postgres, template0, template1 FROM PUBLIC, afterlink_reader;
REVOKE CREATE, TEMP ON DATABASE afterlink_slice FROM PUBLIC, afterlink_reader;
REVOKE CREATE ON SCHEMA public FROM PUBLIC, afterlink_reader;
GRANT USAGE ON SCHEMA public TO afterlink_reader;
GRANT SELECT ON public.library_meta, public.articles, public.snapshots, public.checked_snapshots, public.artifacts, public.images,
  public.metadata_overrides, public.search_documents, public.search_parts TO afterlink_reader;
GRANT SELECT (subscription_id, feed_id, name, host) ON public.subscription_labels TO afterlink_reader;
GRANT SELECT (discovery_id, identity, url, title, author, published_at, first_seen_at, last_seen_at, decision, article_id, reaction, origin_removed)
  ON public.discoveries TO afterlink_reader;
GRANT SELECT ON public.discovery_origins TO afterlink_reader;
GRANT SELECT (id, state) ON public.batches TO afterlink_reader;
GRANT SELECT (article_id, job_no, batch_id, cancelled, superseded, finished_at, failure, lease_until, next_at, attempts, images_only,
  images_incomplete, html_origin, expected_snapshot_id, checkpoint_id, operation_id, html_source, html_confirmed, rebuild, created_at,
  legacy_operation, legacy_stage, legacy_error, legacy_warning, legacy_updated_at, html_size, legacy_source_failure) ON public.jobs TO afterlink_reader;
GRANT SELECT (article_id, revision, snapshot_id, delivered_at) ON public.outbox TO afterlink_reader;
SQL
  then
    echo 'Не удалось настроить чтение PostgreSQL' >&2
    exit 1
  fi
}

use_object_client() {
  local put_status=403 list_status=403
  if [[ ${1-} == --compare ]]; then list_status=200; fi
  if [[ ${1-} == --app-web ]]; then put_status=412; fi
  AWS_ACCESS_KEY_ID=$(openssl rand -hex 10)
  AWS_SECRET_ACCESS_KEY=$(openssl rand -hex 20)
  if ! docker exec -i -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY "$s3" sh -es -- "${1-}" >/dev/null 2>&1 <<'SH'
HOME=$(mktemp -d)
export HOME
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY"
actions='"s3:GetObject"'
if [ "$1" = --app-web ]; then actions='"s3:GetObject","s3:PutObject"'; fi
list=''
if [ "$1" = --compare ]; then list='{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::afterlink-slice"]},'; fi
cat >"$HOME/policy.json" <<JSON
{"Version":"2012-10-17","Statement":[
  $list
  {"Effect":"Allow","Action":[$actions],"Resource":["arn:aws:s3:::afterlink-slice/*"]}
]}
JSON
rc admin policy create local web "$HOME/policy.json"
rc admin user add local "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY"
rc admin policy attach local web --user "$AWS_ACCESS_KEY_ID"
SH
  then
    echo 'Не удалось настроить доступ к объектам RustFS' >&2
    exit 1
  fi

  # Даже при ошибке в политике условный PUT не заменит существующий маркер.
  local marker="$AWS_ENDPOINT_URL_S3/$S3_BUCKET/afterlink-library"
  if [[ $(s3_status "$marker") != 200 || $(s3_status -H 'If-None-Match: *' -X PUT -d '' "$marker") != "$put_status" ||
    $(s3_status "$AWS_ENDPOINT_URL_S3/$S3_BUCKET?list-type=2&max-keys=1") != "$list_status" ]]; then
    echo 'Права на чтение, запись или просмотр списка ключей RustFS не соответствуют сценарию' >&2
    exit 1
  fi
}

compare_copy() {
  PGUSER=afterlink_auditor
  PGPASSWORD=$(openssl rand -hex 24)
  local sql=(docker exec -i "$pg" psql -Xq -U postgres -d afterlink_slice -v ON_ERROR_STOP=1)
  if ! "${sql[@]}" 2>/dev/null <<SQL
CREATE ROLE afterlink_auditor LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '$PGPASSWORD';
REVOKE ALL ON DATABASE postgres, template0, template1 FROM PUBLIC;
REVOKE CREATE, TEMP ON DATABASE afterlink_slice FROM PUBLIC;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO afterlink_auditor;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO afterlink_auditor;
SQL
  then
    echo 'Не удалось ограничить права сверки' >&2
    exit 1
  fi
  use_object_client --compare
  unset AFTERLINK_TARGET_BYTES
  local compare=(/usr/bin/sandbox-exec -p '(version 1)(allow default)(deny file-write*)(deny network-outbound)(allow network-outbound (remote ip "localhost:*"))'
    "$AFTERLINK_MIGRATOR" --from-dir "$AFTERLINK_COMPARE_DIR")
  if [[ ${1-} == --recover ]]; then
    "${compare[@]}" --compare=PostgreSQL --compare=Kubernetes --compare='"HTTP 429"' --compare=Linux
    return
  fi
  local queries=(--compare='"Текущий контур"' --compare=Прежний --compare=Проверка --compare=Многотомник)
  reject_compare() {
    local reason=$1 code=0
    shift
    "${compare[@]}" "$@" >"$work/rejected" 2>&1 || code=$?
    if [[ $code != 1 ]] || ! grep -Fq "сверка не пройдена: $reason" "$work/rejected" || grep -Eq 'https?://|password|\.example|контур|Подмена' "$work/rejected"; then
      echo "Нет безопасного отказа: $reason" >&2
      exit 1
    fi
  }
  "${compare[@]}" "${queries[@]}" | tee "$work/compared"
  grep -q 'queries=4 hits=53 fragments=52' "$work/compared"
  reject_compare 'нужен хотя бы один запрос с цитатой' --compare=Проверка
  # Каждое изменение — только в одноразовой БД и только между проверками.
  "${sql[@]}" -c "UPDATE public.snapshots SET metadata=jsonb_set(metadata,'{Title}','\"Подмена\"') WHERE id=2"
  reject_compare 'не совпадает карточка или история' "${queries[@]}"
  "${sql[@]}" -c "UPDATE public.snapshots SET metadata=jsonb_set(metadata,'{Title}','\"Проверка переноса\"') WHERE id=2; DELETE FROM public.search_parts"
  reject_compare 'не подтверждены индексы, выдача или цитаты запроса №1' "${queries[@]}"
}

s3_status() {
  printf 'user = "%s:%s"\n' "$AWS_ACCESS_KEY_ID" "$AWS_SECRET_ACCESS_KEY" |
    curl -q -sS --noproxy '*' --max-time 5 --config - --aws-sigv4 "aws:amz:$AWS_REGION:s3" \
      -o /dev/null -w '%{http_code}' "$@"
}

extend_schema() {
  { cat ops/offline.sql && cat "$1"; } | docker exec -i "$pg" psql -Xq -U afterlink -d afterlink_slice -v ON_ERROR_STOP=1 -1 -f -
}

enable_deletion() {
  AFTERLINK_DELETE_ID=$(openssl rand -hex 10)
  AFTERLINK_DELETE_SECRET=$(openssl rand -hex 20)
  export AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
  docker exec -i -e AFTERLINK_DELETE_ID -e AFTERLINK_DELETE_SECRET "$s3" sh -es -- afterlink-slice <ops/deletion-policy.sh >/dev/null 2>&1
  extend_schema ops/deletion.sql
}

job_count() {
  docker exec "$pg" psql -XAt -U afterlink -d afterlink_slice -v ON_ERROR_STOP=1 -c 'SELECT count(*) FROM public.jobs'
}

run_preview() {
  local url deadline jobs scenario=preview
  local -a server
  use_object_client "$1"
  if [[ $1 == --app-web ]]; then
    scenario=app
    export AFTERLINK_LOG_FORMAT=text
    enable_deletion
    run_checked TestMissingWebFixture
    if [[ ${INSTALLED_UI:-} == 1 ]]; then export AFTERLINK_UI=installed; fi
    # На одноразовой паре убираем обратный отсчёт тестовых лимитов: он меняет ETag каждую секунду.
    docker exec "$pg" psql -X -U afterlink -d afterlink_slice -v ON_ERROR_STOP=1 -c 'UPDATE public.http_limits SET until=0' >/dev/null
    server=(/usr/bin/sandbox-exec -p '(version 1)(allow default)(deny file-write*)(deny network-outbound)(allow network-outbound (remote ip "localhost:*"))' "$work/pgapp" serve --port 0)
  elif [[ $1 == --feeds || $1 == --feeds-web ]]; then
    scenario=direct
    go build -tags=slice -o "$work/direct" ./tests/storage/direct
    server=("$work/direct" serve)
  else
    use_reader
    go build -o "$work/preview" ./tests/storage/preview
    server=("$work/preview")
  fi
  (cd "$work" && exec "${server[@]}") >"$work/url" 2>&1 &
  preview_pid=$!
  unset "${!PG@}" "${!AWS_@}" S3_BUCKET AFTERLINK_DELETE_ID AFTERLINK_DELETE_SECRET
  deadline=$((SECONDS + 30))
  until [[ -s $work/url ]] && IFS= read -r url <"$work/url"; do
    if ! kill -0 "$preview_pid" 2>/dev/null || (( SECONDS >= deadline )); then
      echo 'Не удалось запустить предпросмотр' >&2
      exit 1
    fi
    sleep 0.1
  done
  if [[ $scenario == app ]]; then url=${url#Afterlink: }; fi
  [[ $url =~ ^http://127\.0\.0\.1:[1-9][0-9]{0,4}$ ]] || { echo 'Неверный URL предпросмотра' >&2; exit 1; }
  if [[ $(curl -q -sS --noproxy '*' --max-time 5 -o /dev/null -w '%{http_code}' "$url/healthz") != 200 ]]; then
    echo 'Предпросмотр не прошёл проверку /healthz' >&2
    exit 1
  fi
  echo "$url"
  if [[ $1 == --web || $1 == --feeds-web || $1 == --app-web ]]; then
    jobs=$(job_count)
    AFTERLINK_PREVIEW_URL=$url node "tests/e2e/$scenario.mjs" &
    web_pid=$!
    wait "$web_pid"
    web_pid=''
    # В каждом из восьми прогонов pgapp: ручная копия, пересборка и партия из одной статьи.
    if [[ $scenario == app ]]; then jobs=$((jobs + 8 * 3)); fi
    [[ $(job_count) == "$jobs" ]] || { echo 'Неожиданное число заданий' >&2; exit 1; }
  else
    wait "$preview_pid"
    preview_pid=''
  fi
}

if [[ ${1-} == --preview || ${1-} == --web || ${1-} == --feeds || ${1-} == --feeds-web || ${1-} == --app-web ]]; then
  trap 'exit 130' INT
  trap 'exit 143' TERM
  trap 'exit 129' HUP
fi
start_services
if [[ ${1-} == --backup ]]; then
  probe=$(openssl rand -hex 16)
  docker exec "$pg" psql -Xq -U postgres -v ON_ERROR_STOP=1 -c "ALTER DATABASE afterlink_slice SET afterlink.probe TO '$probe'"
  AFTERLINK_SLICE_PROBE="$probe" run_checked TestOccupiedTarget -race
  AFTERLINK_SLICE_PROBE="$probe" run_checked TestRustFS -race
  remove_services
  start_services
fi
if [[ $# == 0 || ${1-} == --backup ]]; then
  run_checked TestSectionSchema -race
fi
if [[ $# == 1 ]]; then
  umask 077
  work=$(mktemp -d)
  work=$(cd "$work" && pwd -P)
  if [[ $1 == --app || $1 == --app-web || $1 == --restore || $1 == --feed-poll || $1 == --failures ]]; then
    CGO_ENABLED=0 go build -mod=readonly -tags=pgapp -trimpath -buildvcs=false -o "$work/pgapp" ./cmd/afterlink
  fi
fi
if [[ $# == 1 && $1 != --failures ]]; then
  if [[ $1 == --compose ]]; then
    bash tests/docker/pg-smoke.sh "$work" "$pg" "$s3"
    exit 0
  fi
  if [[ $1 == --recover || $1 == --upgrade ]]; then
    # Только новая пара с собственными случайными ключами, без процессов приложения.
    : "${BACKUP_DIR:?Укажите путь к доверенному комплекту}"
    action=restore
    if [[ $1 == --upgrade ]]; then action=upgrade; fi
    dist/afterlink-backup "$action" --dir "$BACKUP_DIR" --offline
    CGO_ENABLED=0 go build -mod=readonly -tags=pgapp -trimpath -buildvcs=false -o "$work/pgapp" ./cmd/afterlink
    "$work/pgapp" verify
    "$work/pgapp" status
    report=$("$work/pgapp" search status)
    echo "$report"
    [[ " $report " == *' lag=0 '* ]]
    if [[ $1 == --recover && -n ${COPY_DIR:-} ]]; then
      AFTERLINK_COMPARE_DIR="$COPY_DIR/restored"
      AFTERLINK_MIGRATOR="$PWD/dist/afterlink-migrate"
      compare_copy --recover
    fi
    exit 0
  fi
  if [[ $1 == --backup || $1 == --feed-poll ]]; then
    CGO_ENABLED=0 go build -mod=readonly -tags=pgapp -trimpath -buildvcs=false -ldflags "-X main.version=${AFTERLINK_BUILD:-slice}" -o "$work/backup" ./cmd/afterlink-backup
  fi
  if [[ $1 == --migrate || $1 == --compare || $1 == --backup ]]; then
    test_package=./internal/migrate
    if [[ $1 == --migrate ]]; then
      test_package=./cmd/afterlink-migrate run_checked TestRejectUnknownFormatBeforeTarget -race
      for scenario in TestCheckSourceFormat TestPrepareRejectsUnrepresentableSource TestCheckSourceRegisteredObjects \
        TestReadFeeds TestFeedUnsupported TestReadLegacyDiscovery TestReadGenericDiscoveries TestReadGenericDiscoveryWrongArticleURL TestFeedConflicts \
        TestJobHistory TestJobManual TestReadGenericJobRedirect TestJobScheduleAndRetry; do
        run_checked "$scenario" -race
      done
    fi
    export AFTERLINK_MIGRATOR="$work/afterlink-migrate" AFTERLINK_RETRY_COPY="$work/retry-copy"
    go build -mod=readonly -trimpath -buildvcs=false -o "$AFTERLINK_MIGRATOR" ./cmd/afterlink-migrate
    scenarios=(TestMigrationInterrupted TestMigrationDatabaseFailure TestMigrationQueue TestMigrationManualCheckpoint TestMigrationRehearsal TestMigrationSwap TestMigrationMismatch)
    if [[ $1 == --backup ]]; then
      test_package=./internal/backup run_checked TestUpgradeSchema -race
      scenarios=(TestMigrationRehearsal)
      export AFTERLINK_BACKUP_FIXTURE=1
    else
      unset AFTERLINK_BACKUP_FIXTURE
      if [[ $1 == --compare ]]; then
        scenarios=(TestCompareFixture)
        export AFTERLINK_COMPARE_DIR="$work/copy"
      fi
    fi
    for scenario in "${scenarios[@]}"; do
      if [[ $scenario != "${scenarios[0]}" ]]; then
        remove_services
        start_services
      fi
      # Оба тома могут использовать один диск виртуальной машины Docker.
      AFTERLINK_TARGET_BYTES=$( { docker exec "$pg" df -Pk /var/lib/postgresql; docker exec "$s3" df -Pk /data; } |
        awk 'NR==2 {min=$4} NR==4 && $4<min {min=$4} END {if (NR!=4 || min<=0) exit 1; printf "%.0f", min*1024}')
      export AFTERLINK_TARGET_BYTES
      run_checked "$scenario" -race -timeout=5m
    done
    if [[ $1 == --compare ]]; then
      compare_copy
    elif [[ $1 == --backup ]]; then
      test_package=./internal/postgres run_checked TestBackupGuard -race
      backup=(/usr/bin/sandbox-exec -p "(version 1)(allow default)(deny file-write*)(allow file-write* (subpath \"$work\"))(deny network-outbound)(allow network-outbound (remote ip \"localhost:*\"))" "$work/backup")
      reject() {
        local code=0
        "${backup[@]}" "$@" >"$work/rejected" 2>&1 || code=$?
        if [[ $code != 1 || ! -s $work/rejected ]] || grep -Eq 'https?://|password|\.example' "$work/rejected"; then
          echo 'Нет безопасного отказа' >&2
          exit 1
        fi
      }
      "${backup[@]}" create --dir "$work/good" --offline
      reject create --dir "$work/good" --offline
      reject restore --dir "$work/good" --offline
      cp -R "$work/good" "$work/broken"
      printf X >>"$work/broken/postgres.dump"
      remove_services
      PGDATABASE=invalid AWS_ACCESS_KEY_ID='' "${backup[@]}" verify --dir "$work/good"
      reject verify --dir "$work/broken"
      start_services
      reject restore --dir "$work/broken" --offline
      "${backup[@]}" restore --dir "$work/good" --offline
      reject restore --dir "$work/good" --offline
      run_checked TestBackupDelays -race
      run_checked TestMigratedRestore -race
      run_checked TestBackupLarge -timeout=2m
      "${backup[@]}" create --dir "$work/large" --offline
      remove_services
      start_services
      reject restore --dir "$work/large" --offline
      run_checked TestBackupReadable -race
      grep -q 'архив восстановлен' "$work/rejected"
      "${backup[@]}" create --dir "$work/repaired" --offline
      remove_services
      start_services
      "${backup[@]}" restore --dir "$work/repaired" --offline
      run_checked TestBackupLargeSearch -timeout=2m
      "${backup[@]}" verify --dir "$work/good"
      # Сравниваем DDL без необязательных оценок, как в обоих старых дампах.
      schema_only() {
        docker exec "$pg" pg_dump -U afterlink -d afterlink_slice --schema-only --no-owner --no-privileges |
          grep -Ev '^\\(un)?restrict '
      }
      docker exec "$pg" psql -X -v ON_ERROR_STOP=1 -U afterlink -d afterlink_slice -c 'ALTER TABLE public.discoveries DROP COLUMN reaction'
      schema_only >"$work/schema-12.sql"
      for version in 10 11; do
        remove_services
        start_services
        legacy="$work/legacy-$version"
        AFTERLINK_LEGACY_DUMP="$legacy" AFTERLINK_LEGACY_SCHEMA=$version test_package=./internal/backup run_checked TestLegacyDump
        "${backup[@]}" verify-legacy --dir "$legacy"
        remove_services
        start_services
        reject restore --dir "$legacy" --offline
        "${backup[@]}" upgrade --dir "$legacy" --offline
        "${backup[@]}" create --dir "$work/upgraded-$version" --offline
        cmp "$legacy/feeds.json" "$work/upgraded-$version/feeds.json"
        schema_only >"$work/schema-upgraded.sql"
        diff -u "$work/schema-12.sql" "$work/schema-upgraded.sql"
        "${backup[@]}" verify-legacy --dir "$legacy"
      done
    fi
    exit 0
  fi
  if [[ $1 == --search ]]; then
    test_tags=slice,pgcorpus
    search_resources idle
    run_checked TestSearchLoad -timeout=10m
    search_resources load
    run_checked TestSearchPages -timeout=10m
    search_resources search
    instance=$(docker exec "$pg" psql -XAt -U afterlink -d afterlink_slice -v ON_ERROR_STOP=1 -c 'SELECT instance_id FROM public.library_meta')
    [[ $instance =~ ^[0-9a-f]{32}$ ]] || exit 1
    start=$SECONDS
    docker restart "$pg" "$s3" >/dev/null
    wait_services
    echo "Перезапуск и готовность служб: $((SECONDS-start)) с"
    search_resources restart
    AFTERLINK_CORPUS_ID=$instance run_checked TestSearchReindex -timeout=12m
    search_resources rebuild
    AFTERLINK_CORPUS_ID=$instance run_checked TestGINMaintenance -timeout=3m
    search_resources maintenance
    exit 0
  fi
  if [[ $1 == --app ]]; then
    AFTERLINK_PGAPP="$work/pgapp" run_checked TestApp
    exit 0
  fi
  if [[ $1 == --feed-poll ]]; then
    run_checked TestSectionControls -race
    remove_services
    start_services
    run_checked TestSectionPoll -race
    "$work/backup" create --dir "$work/sections" --offline
    remove_services
    start_services
    "$work/backup" restore --dir "$work/sections" --offline
    run_checked TestSectionRestore -race
    remove_services
    start_services
    run_checked TestFeedDeletion -race
    remove_services
    start_services
    run_checked TestFeedRemovalRace -race
    remove_services
    start_services
    run_checked TestFeedParallel -race
    run_checked TestFeedNetwork -race
    docker restart "$pg" "$s3" >/dev/null
    wait_services
    run_checked TestFeedResume -race
    remove_services
    start_services
    run_checked TestPollSetup -race
    use_object_client
    go build -tags=slice -o "$work/direct" ./tests/storage/direct
    code=0
    report=$("$work/direct" feeds poll 2>&1) || code=$?
    [[ $code == 1 && $report == *'HTTP 404'* && $report == *'Записей: 0'* && $report == *'Лент: 2; ошибок: 1'* &&
      $report != *'private'* && $report != *'.example'* && $report != *'token='* ]] || { echo 'Не пройден опрос двух лент' >&2; exit 1; }
    report=$("$work/direct" feeds poll)
    [[ $report == 'Лент: 0; ошибок: 0' ]] || { echo 'Повтор до срока' >&2; exit 1; }
    status=$("$work/pgapp" status)
    [[ $status == 'articles=0 '* && $status == *' jobs=0 '* && $status == *' feeds=2 feeds_paused=0 feeds_priming=1 feeds_active=1 feeds_retired=0 feeds_blocked=1 discoveries=0 '* ]] || exit 1
    echo 'Два процесса добавили одну подписку; 404 не прервал опрос, повтор до срока не выполнен.'
    exit 0
  fi
  run_checked TestSlice -race
  if [[ $1 == --processing ]]; then
    run_checked TestProcessing -race
    run_checked TestBrowserPublication -race
    run_checked TestCardJobs -race
    remove_services
    start_services
    run_checked TestMissingCopy -race
    exit 0
  fi
  if [[ $1 == --index ]]; then
    run_checked TestIndexAdmin -race
    run_checked TestRanking -race
    exit 0
  fi
  if [[ $1 == --feed-load ]]; then
    run_checked TestFeedLoad
    exit 0
  fi
  if [[ $1 != --restore ]]; then
    run_preview "$1"
    exit 0
  fi
  run_checked TestColdQueueRebuild
  docker exec "$pg" pg_dump -Fc -U afterlink -d afterlink_slice \
    --exclude-table-data=public.search_documents --exclude-table-data=public.search_parts >"$work/postgres.dump"
  status=$("$work/pgapp" status)
  [[ $status =~ ^([a-z_]+=[0-9]+[[:space:]]?)+$ && $status == *' feeds=8 '* ]] || { echo 'Неверный статус' >&2; exit 1; }
  echo "$status"
  check_export() {
    local expected=$1 report
    shift
    report=$("$work/pgapp" export "$@")
    [[ $report == "$expected" ]] || { echo 'Неверный отчёт экспорта' >&2; exit 1; }
    echo "$report"
  }
  check_export "${status%% *}" articles --output "$work/articles.txt"
  check_export 'feeds=8 unknown=2' feeds --output "$work/feeds.json"
  check_export 'feeds=5 unknown=2' feeds --format rss --output "$work/rss.json"
  check_export 'feeds=1 unknown=2' feeds --format atom --output "$work/atom.json"
  code=0
  "$work/pgapp" export feeds --output "$work/articles.txt" 2>/dev/null || code=$?
  [[ $code == 1 ]] || { echo 'Не защищён существующий файл экспорта' >&2; exit 1; }
  code=0
  "$work/pgapp" export feeds --format invalid --output "$work/invalid.json" 2>/dev/null || code=$?
  [[ $code == 2 && ! -e $work/invalid.json ]] || { echo 'Принят неверный формат' >&2; exit 1; }
  AFTERLINK_COLD_DIR=$work run_checked TestColdExport
  AFTERLINK_COLD_DIR=$work run_checked TestColdVerify

  remove_services
  start_services
  docker exec -i "$pg" pg_restore -U afterlink -d afterlink_slice \
    --exit-on-error --no-owner --no-acl --single-transaction <"$work/postgres.dump"
  AFTERLINK_COLD_DIR=$work run_checked TestColdRestore
  enable_deletion
  # Воспроизводим прежнюю схему только на одноразовой восстановленной паре.
  docker exec "$pg" psql -Xq -U afterlink -d afterlink_slice -v ON_ERROR_STOP=1 -c 'ALTER TABLE public.discoveries DROP COLUMN reaction'
  run_checked TestWithoutReactions
  extend_schema internal/postgres/reactions.sql
  run_checked TestReactionUpgrade -race
  run_checked TestDeleteArticle -race
  exit 0
fi

go test -race -count=1 -tags=slice -run '^TestSlice' ./internal/postgres
[[ $# == 1 ]] || exit 0

export AFTERLINK_PGAPP="$work/pgapp"
go test -c -race -tags=slice -o "$work/postgres.test" ./internal/postgres
mkfifo "$work/control"
# Тест сообщает о готовности через FIFO на fd 3; по stdin получает состояние и новые адреса.
# shellcheck disable=SC2094
{
  for service in pg s3; do
    if [[ $service == pg ]]; then id=$pg; else id=$s3; fi
    read -r action
    [[ $action == "stop $service" ]]
    docker stop "$id" >/dev/null
    echo stopped
    read -r action
    [[ $action == "start $service" ]]
    docker start "$id" >/dev/null
    wait_services
    echo "$PGPORT $AWS_ENDPOINT_URL_S3"
  done
} <"$work/control" | "$work/postgres.test" -test.v -test.timeout=4m -test.run='^TestFailures$' 3>"$work/control"
