#!/usr/bin/env bash
# Только пустой испытательный стенд. Не передаём приложению право удаления.
set -euo pipefail
: "${1:?Используйте make docker-storage-contract}"
cd "$(dirname "$0")/../.."
work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
trap 'rm -rf "$work"' EXIT
go build -o "$work/migrate" ./cmd/afterlink-migrate
go run ./cmd/afterlink init --data-dir "$work/copy"
check=("$work/migrate" --dry-run --from-dir "$work/copy")
unset PGSERVICE PGSERVICEFILE PGOPTIONS
set -a
# shellcheck disable=SC1091
source "$HOME/.config/afterlink/stand-04/client.env"
set +a
"${check[@]}"
make docker-storage-check
go test -count=1 -tags storage ./internal/postgres
PROBE_ARTICLE=$(openssl rand -hex 32)
PROBE_NAME=$(openssl rand -hex 16)
export PROBE_ARTICLE PROBE_NAME
key="objects/$PROBE_ARTICLE/$PROBE_NAME.md"
if ! go test -count=1 -race -tags storage ./tests/storage; then
  echo "Проверьте тестовый ключ $key перед повтором" >&2
  exit 1
fi
if "${check[@]}" >"$work/out" 2>"$work/diag" || ! grep -q 'бакет RustFS не пуст' "$work/diag"; then
  echo "Ожидался отказ на непустом бакете, ключ $key оставлен для разбора" >&2
  exit 1
fi
"$@" exec -T s3 sh -es -- "$key" <<'SH'
HOME=$(mktemp -d)
export HOME
trap 'rm -rf "$HOME"' EXIT
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY" >/dev/null
rc object remove --force "local/afterlink-test/$1" >/dev/null
SH
"${check[@]}"
