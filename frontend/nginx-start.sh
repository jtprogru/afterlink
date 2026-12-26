#!/bin/sh
set -eu
for port in "$AFTERLINK_PORT" "$AFTERLINK_API_PORT"; do
  case $port in ''|0*|*[!0-9]*|??????*) echo 'Неверный порт' >&2; exit 1;; esac
  [ "$port" -le 65535 ] || { echo 'Неверный порт' >&2; exit 1; }
done
[ "$AFTERLINK_PORT" != "$AFTERLINK_API_PORT" ] || { echo 'Порты UI и API должны различаться' >&2; exit 1; }
[ "${1:-}" != --check-ports ] || exit 0
envsubst "\$AFTERLINK_PORT \$AFTERLINK_API_PORT" </etc/nginx/nginx.conf.template >/tmp/nginx.conf
exec nginx -c /tmp/nginx.conf -g 'daemon off;'
