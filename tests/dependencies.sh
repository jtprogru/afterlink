#!/usr/bin/env bash
# Проверяем собственные импорты отдельно: pgx может зависеть от database/sql.
set -euo pipefail
export CGO_ENABLED=0
module=github.com/jtprogru/afterlink
schema='feed_origins.sql feeds.sql http.sql images.sql inbox.sql outbox.sql reactions.sql schedule.sql schema.sql sections.sql'
check_graph() {
  [[ -n $1 ]] && ! grep -Eiq 'sqlite|/afterlink-migrate$|/internal/migrate$' <<<"$1"
}
if check_graph $'fmt\nmodernc.org/sqlite/lib'; then echo 'Не обнаружена запрещённая зависимость' >&2; exit 1; fi
for tags in '' uiapi smoke e2e e2e,uiapi slice pgcorpus slice,pgcorpus smoke,e2e,slice,pgcorpus; do
  list=(go list -mod=readonly -tags="$tags")
  deps=$("${list[@]}" -deps -test ./...)
  check_graph "$deps" || { echo "Запрещённая зависимость или пустой граф: $tags" >&2; exit 1; }
  files=$("${list[@]}" -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}} {{join .EmbedFiles " "}} {{join .TestEmbedFiles " "}} {{join .XTestEmbedFiles " "}}' ./...)
  if grep -E '(^| )database/sql( |$)' <<<"$files"; then exit 1; fi
  embedded=$(awk '{for(i=2;i<=NF;i++) if($i ~ /\.sql$/) print $1 "/" $i}' <<<"$files")
  expected=$(for file in $schema; do echo "$module/internal/postgres/$file"; done)
  [[ $embedded == "$expected" ]] || { echo "Неожиданный набор встроенных схем: $embedded" >&2; exit 1; }
done
for tags in '' uiapi; do
  for app in afterlink afterlink-backup; do
    deps=$(go list -mod=readonly -tags="$tags" -deps "./cmd/$app")
    check_graph "$deps"
    for dep in "$module/internal/postgres" github.com/jackc/pgx/v5 "$module/internal/rustfs"; do
      grep -Fxq "$dep" <<<"$deps" || { echo "Нет $dep в $app ($tags)" >&2; exit 1; }
    done
  done
done
