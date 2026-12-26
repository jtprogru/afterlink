#!/bin/sh
# Выполняется внутри RustFS. Не даём удалять маркер установки или объекты другого бакета.
set +x
set -eu
case $1 in afterlink-test|afterlink-slice) ;; *) exit 1 ;; esac
HOME=$(mktemp -d)
export HOME
trap 'rm -rf "$HOME"' EXIT
rc alias set local http://127.0.0.1:9000 "$RUSTFS_ACCESS_KEY" "$RUSTFS_SECRET_KEY"
cat >"$HOME/policy.json" <<JSON
{"Version":"2012-10-17","Statement":[
  {"Effect":"Allow","Action":["s3:ListBucket","s3:GetBucketLocation"],"Resource":["arn:aws:s3:::$1"]},
  {"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::$1/*"]},
  {"Effect":"Allow","Action":["s3:DeleteObject"],"Resource":["arn:aws:s3:::$1/objects/*"]}
]}
JSON
rc admin policy create local afterlink-delete "$HOME/policy.json"
rc admin user add local "$AFTERLINK_DELETE_ID" "$AFTERLINK_DELETE_SECRET"
rc admin policy attach local afterlink-delete --user "$AFTERLINK_DELETE_ID"
