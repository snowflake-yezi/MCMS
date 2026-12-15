#!/usr/bin/env bash
set -euo pipefail
umask 077

here=$(cd -- "$(dirname -- "$0")" && pwd)
compose=$here/receive.compose.yaml
project=mcms-receive
shared=/opt/mcms/shared
backup= action= confirm= disposable= network= stopped=
staging= switched= tls_dir= policy=current min_sync_seq=
usage='restore-mcms.sh --backup-dir DIR (--verify-isolated | --apply --confirm-destructive [--tls-dir DIR] [--min-sync-seq N]) [--allow-legacy] [--compose-file PATH] [--project-name NAME] [--shared-dir DIR]'
die() { printf '%s\n' "$1" >&2; exit 1; }
while (($#)); do
    case $1 in
        --verify-isolated|--apply) [[ -z $action ]] || die "$usage"; action=${1#--} ;;
        --confirm-destructive) confirm=yes ;;
        --allow-legacy) policy=allow-legacy ;;
        --tls-dir) tls_dir=${2:?}; shift ;;
        --min-sync-seq) min_sync_seq=${2:?}; shift ;;
        --backup-dir) backup=${2:?}; shift ;;
        --compose-file) compose=${2:?}; shift ;;
        --project-name) project=${2:?}; shift ;;
        --shared-dir) shared=${2:?}; shift ;;
        -h|--help) echo "$usage"; exit ;;
        -*) die "$usage" ;;
        *) [[ -z $backup ]] || die "$usage"; backup=$1 ;;
    esac
    shift
done
[[ -n $action && -n $backup ]] || die "$usage"
[[ $action != apply || $confirm == yes ]] || die 'Refusing --apply without --confirm-destructive'
[[ -f $backup/SHA256SUMS ]] || die 'Missing SHA256SUMS'
[[ -z $tls_dir || $action == apply ]] || die '--tls-dir requires --apply'
if [[ -n $min_sync_seq ]]; then
    [[ $action == apply ]] || die '--min-sync-seq requires --apply'
    [[ $min_sync_seq =~ ^[0-9]{1,19}$ ]] || die 'Invalid --min-sync-seq'
    python3 -c 'import sys; sys.exit(int(sys.argv[1]) + 1000 >= 2**63 - 1)' "$min_sync_seq" || die 'Invalid --min-sync-seq'
fi
files=(python3 -B "$here/recovery-files.py")
"${files[@]}" verify "$backup" "$action" "$policy" "$tls_dir"

cleanup() {
    local status=$?
    if [[ -z $switched && $staging =~ ^mcms_restoring_[0-9]{14}_[a-f0-9]{12}$ ]]; then
        docker exec "$pg" dropdb --if-exists -U mcms "$staging" >/dev/null 2>&1 || {
            echo "Check unswitched staging database $staging" >&2; status=1;
        }
    fi
    if [[ -n $disposable ]]; then
        docker rm -fv "$disposable" >/dev/null 2>&1 || { echo 'Disposable container cleanup failed' >&2; status=1; }
    fi
    if [[ -n $network ]]; then
        docker network rm "$network" >/dev/null 2>&1 || { echo 'Drill network cleanup failed' >&2; status=1; }
    fi
    if ((status)); then
        echo "Restore failed during $phase" >&2
        if [[ -n $stopped ]]; then
            "${dc[@]}" stop mcms stalwart caddy >/dev/null 2>&1 || echo 'Check service shutdown immediately' >&2
        fi
    fi
    exit "$status"
}
phase=preflight
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
db=(python3 -B "$here/recovery-db.py")
if [[ $action == verify-isolated ]]; then
    phase='isolated PostgreSQL startup'
    # Only clean up the ID we created, never an existing namesake. No production
    # network, volumes, credentials or Compose operations in this branch.
    export POSTGRES_PASSWORD
    POSTGRES_PASSWORD=$(openssl rand -hex 32)
    drill_port=${MCMS_DRILL_PORT:-54335}
    [[ $drill_port =~ ^[1-9][0-9]{0,4}$ && $drill_port -le 65535 ]] || die 'Invalid MCMS_DRILL_PORT'
    network=$(docker network create --internal "mcms-dr-f2-$$")
    disposable=$(docker create --name "${MCMS_DRILL_CONTAINER:-mcms-pg-f2}" --network "$network" \
        -p "127.0.0.1:$drill_port:5432" \
        -e POSTGRES_USER=mcms -e POSTGRES_PASSWORD postgres:17-alpine 2>/dev/null)
    unset POSTGRES_PASSWORD
    pg=$disposable
    database=mcms
    docker start "$pg" >/dev/null
else
    ((EUID == 0)) || die 'Apply requires root'
    [[ $shared == /* && $shared != / && ! -L $shared ]] || die 'Unsafe shared directory'
    unset MCMS_DB_PASSWORD MCMS_SECRETS_KEY MCMS_SECRETS_KEY_PREVIOUS MCMS_IMAGE MCMS_MX_HOST MCMS_WEB_HOST
    [[ $project =~ ^[a-z0-9][a-z0-9_-]*$ ]] || die 'Invalid Compose project'
    dc=(docker compose -p "$project" --env-file "$backup/runtime.env" -f "$compose")
    archive=$(realpath -e -- "$backup")
    [[ $archive != "$shared" && $archive != "$shared/"* && $shared != "$archive/"* ]] || die 'Backup overlaps shared directory'
    if [[ -n $tls_dir ]]; then
        tls_dir=$(realpath -e -- "$tls_dir")
        [[ $tls_dir != "$shared/tls" && $tls_dir != "$shared/tls/"* ]] || die 'Use a separate replacement TLS directory'
    fi
    "${dc[@]}" config --format json 2>/dev/null | "${files[@]}" layout "$shared" "$backup/runtime.env" "$project" "$policy"
    docker image inspect caddy:2-alpine >/dev/null 2>&1
    install -d -m 0700 "$shared"
    exec 9<"$shared"
    flock -n 9 || die 'Another recovery operation is in progress'
    phase=quiesce
    stopped=yes
    "${dc[@]}" stop -t 120 mcms stalwart caddy >/dev/null 2>&1
    phase='target PostgreSQL startup'
    "${dc[@]}" up -d --wait --no-deps --force-recreate postgres >/dev/null 2>&1
    pg=$("${dc[@]}" ps -q postgres 2>/dev/null)
    "${files[@]}" network "$backup" "$project" apply
fi
# The entrypoint's temporary init server only accepts Unix sockets. Use the
# container address for the password check (loopback may have a trust rule).
for ((i=0; i<60; i++)); do
    if docker exec "$pg" pg_isready -q -t 2 -h 127.0.0.1 -U mcms 2>/dev/null &&
        docker exec "$pg" sh -ec 'PGCONNECT_TIMEOUT=2 PGPASSWORD="$POSTGRES_PASSWORD" psql -Xw -h "$HOSTNAME" -U mcms -d postgres -c "SELECT 1"' >/dev/null 2>&1; then
        break
    fi
    sleep 1
done
((i<60)) || die 'PostgreSQL TCP startup or authentication timeout; check archived database password'
if [[ $action == apply ]]; then
    suffix=$(date -u +%Y%m%d%H%M%S)_$(openssl rand -hex 6)
    database=mcms_restoring_$suffix
    docker exec "$pg" createdb -U mcms "$database"
    staging=$database
fi

phase=pg_restore
docker exec -i "$pg" pg_restore --exit-on-error --single-transaction --clean --if-exists \
    --no-owner --no-acl -U mcms -d "$database" <"$backup/postgres.dump" >/dev/null 2>&1
phase='row counts, mailbox statistics and corrupt rows'
"${db[@]}" audit "$backup" "$pg" "$database" </dev/null
if [[ $action == verify-isolated ]]; then exit 0; fi

phase='session invalidation and sync_seq reconciliation'
"${db[@]}" prepare "$backup" "$pg" "$database" "${min_sync_seq:-0}" </dev/null
echo 'SECURITY WARNING: Restored sessions cleared. Keep external traffic blocked until you reconcile revoked API keys (mcms_api_key), disabled users, password resets and Open API consumer cursors. All users must sign in again.' >&2

phase='SMTP policy grants'
if [[ -f $backup/smtp-pause.json ]]; then
    "${db[@]}" pause "$backup" "$pg" "$database" >/dev/null 2>&1
fi
phase=configuration
install -m 0600 "$backup/runtime.env" "$shared/runtime.env"
install -o 65532 -g 65532 -m 0400 "$backup/receive.json" "$backup/directory.json" "$shared/"
"${files[@]}" restore-admin "$backup" "$shared"
if [[ -e $shared/tls ]]; then mv -T "$shared/tls" "$shared/tls.before-$suffix"; fi
if [[ -n $tls_dir ]]; then
    install -d -m 0700 "$shared/tls"
    install -m 0600 "$tls_dir/privkey.pem" "$tls_dir/fullchain.pem" "$shared/tls/"
else
    cp -R "$backup/tls" "$shared/tls"
fi
chown root:2000 "$shared/tls" "$shared/tls/privkey.pem"
chmod 0750 "$shared/tls"
chmod 0640 "$shared/tls/privkey.pem"
chmod 0644 "$shared/tls/fullchain.pem"
install -d -m 0755 "$shared/acme"

phase=volumes
"${dc[@]}" create --no-recreate stalwart >/dev/null 2>&1
stalwart=$("${dc[@]}" ps -aq stalwart 2>/dev/null)
mounts=$(docker inspect -f '{{range .Mounts}}{{println .Name .Destination}}{{end}}' "$stalwart" 2>/dev/null)
grep -Fxq "${project}_mail_config /etc/stalwart" <<<"$mounts"
grep -Fxq "${project}_mail_data /var/lib/stalwart" <<<"$mounts"
for volume in mail_config mail_data; do
    docker run -i --rm --network none --entrypoint sh \
        --mount "type=volume,src=${project}_$volume,dst=/mail" caddy:2-alpine \
        -ec 'cd /mail; rm -rf -- ./* ./.[!.]* ./..?*; tar --numeric-owner -xzf -' \
        <"$backup/$volume.tar.gz" >/dev/null 2>&1
done
phase='database switch'
docker exec -i "$pg" psql -Xq -v ON_ERROR_STOP=1 -U mcms -d postgres >/dev/null 2>&1 <<SQL
BEGIN;
ALTER DATABASE mcms RENAME TO mcms_before_$suffix;
ALTER DATABASE $database RENAME TO mcms;
ALTER DATABASE mcms_before_$suffix ALLOW_CONNECTIONS false;
COMMIT;
SQL
switched=yes
phase='service startup and health check'
"${dc[@]}" up -d --wait --wait-timeout 180 --no-deps --force-recreate stalwart mcms caddy >/dev/null 2>&1
[[ $(curl --noproxy '*' -s --max-time 10 --retry 5 --retry-connrefused -o /dev/null \
    -w '%{http_code}' http://127.0.0.1:18082/api/v1/status) == 200 ]]
phase='authenticated directory query; check Stalwart allowedIps and TLS'
"${files[@]}" directory "$shared"
stopped=
echo "Restore healthy. Previous database: mcms_before_$suffix (connections disabled)"
