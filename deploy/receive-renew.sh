#!/bin/sh
set -eu
[ "${RENEWED_LINEAGE:-}" = /etc/letsencrypt/live/mcms-receive ] || exit 0
umask 077
install -m 0644 "$RENEWED_LINEAGE/fullchain.pem" /opt/mcms/shared/tls/fullchain.pem.next
install -g 2000 -m 0640 "$RENEWED_LINEAGE/privkey.pem" /opt/mcms/shared/tls/privkey.pem.next
mv /opt/mcms/shared/tls/fullchain.pem.next /opt/mcms/shared/tls/fullchain.pem
mv /opt/mcms/shared/tls/privkey.pem.next /opt/mcms/shared/tls/privkey.pem
docker compose --env-file /opt/mcms/shared/runtime.env -f /opt/mcms/current/deploy/receive.compose.yaml exec -T caddy caddy reload --config /etc/caddy/Caddyfile --force
docker compose --env-file /opt/mcms/shared/runtime.env -f /opt/mcms/current/deploy/receive.compose.yaml restart stalwart
