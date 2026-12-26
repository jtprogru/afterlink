#!/usr/bin/env bash
# Только из остановленного контейнера: исходный том не монтируется в новое приложение.
set -euo pipefail
umask 077
: "${COPY_DIR:?Задайте COPY_DIR — новый каталог в защищённом месте}"
[[ ${OFFLINE:-} == 1 && $COPY_DIR == /* && $(cd "$(dirname "$COPY_DIR")" && pwd -P) == "$(dirname "$COPY_DIR")" ]]
web=$(docker compose ps -aq afterlink)
worker=$(docker compose ps -aq worker)
[[ -n $web && -n $worker ]]
volume() {
  docker inspect --format '{{range .Mounts}}{{if and (eq .Destination "/library") (eq .Type "volume")}}{{.Name}}{{end}}{{end}}' "$1"
}
source_volume=$(volume "$web")
[[ -n $source_volume && $source_volume == "$(volume "$worker")" ]]
closed() {
  local active
  active=$(docker ps -q --filter "volume=$source_volume")
  [[ -z $active ]] || { echo 'Том ещё используется. Остановите все процессы записи.' >&2; exit 1; }
}
closed
mkdir -m 700 "$COPY_DIR"
cd "$COPY_DIR"
printf '%s\n' "$source_volume" >volume
for service in "$web" "$worker"; do
  docker inspect --format '{{.Image}}' "$service" >>images
done
docker image save -o sqlite-images.tar "$(head -1 images)" "$(tail -1 images)"
docker cp "$web:/library/." - >sqlite.tar
closed
shasum -a 256 sqlite.tar sqlite-images.tar images volume >SHA256SUMS
shasum -a 256 -c SHA256SUMS
mkdir -m 700 restored
tar -xf sqlite.tar -C restored --no-same-owner
[[ -s restored/.afterlink && -d restored/objects && -s restored/afterlink.sqlite3 ]]
for suffix in journal wal shm; do [[ ! -e restored/afterlink.sqlite3-$suffix ]]; done
# Только производный индекс восстанавливаем заново, на другом inode и пути.
mkdir -m 700 old-index
for file in restored/search.sqlite3*; do
  if [[ -f $file ]]; then mv "$file" old-index/; fi
done
cli="$OLDPWD/dist/afterlink"
"$cli" --version
"$cli" status --data-dir "$PWD/restored"
"$cli" export articles --data-dir "$PWD/restored" --output "$PWD/articles.txt"
"$cli" export feeds --data-dir "$PWD/restored" --output "$PWD/feeds.json"
shasum -a 256 restored/afterlink.sqlite3 restored/.afterlink articles.txt feeds.json >SOURCE.sha256
"$cli" verify --data-dir "$PWD/restored" >verification.txt
"$cli" search rebuild --data-dir "$PWD/restored"
"$cli" search status --data-dir "$PWD/restored"
shasum -a 256 -c SOURCE.sha256
