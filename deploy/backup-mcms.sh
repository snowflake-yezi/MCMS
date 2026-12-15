#!/usr/bin/env bash
set -euo pipefail
umask 077

here=$(cd -- "$(dirname -- "$0")" && pwd)
compose=$here/receive.compose.yaml
project=mcms-receive
shared=/opt/mcms/shared
output=/opt/mcms/backups
env_file= retention= pg= stage=
mode=full
policy=current
restart=()
die() { printf '%s\n' "$1" >&2; exit 1; }
usage='backup-mcms.sh [--allow-legacy] [--compose-file PATH] [--project-name NAME] [--env-file PATH] [--shared-dir DIR] [--output-dir DIR] [--retention-days N] [--postgres-only [--postgres-container ID]]'
while (($#)); do
    case $1 in
        --postgres-only) mode=postgres; shift; continue ;;
        --allow-legacy) policy=allow-legacy; shift; continue ;;
        -h|--help) echo "$usage"; exit ;;
        --compose-file) compose=${2:?} ;;
        --project-name) project=${2:?} ;;
        --env-file) env_file=${2:?} ;;
        --shared-dir) shared=${2:?} ;;
        --output-dir) output=${2:?} ;;
        --retention-days) retention=${2:?} ;;
        --postgres-container) pg=${2:?} ;;
        *) die "$usage" ;;
    esac
    shift 2
done
[[ -z $retention || $retention =~ ^[1-9][0-9]*$ ]] || die 'Retention must be a positive integer'
[[ -z $pg || $mode == postgres ]] || die 'Only --postgres-only accepts a container override'
env_file=${env_file:-$shared/runtime.env}
[[ $project =~ ^[a-z0-9][a-z0-9_-]*$ ]] || die 'Invalid Compose project'
dc=(docker compose -p "$project" --env-file "$env_file" -f "$compose")
files=(python3 -B "$here/recovery-files.py")
cleanup() {
    local status=$?
    if ((${#restart[@]})); then
        "${dc[@]}" start "${restart[@]}" >/dev/null 2>&1 || { echo 'Service restart failed!' >&2; status=1; }
    fi
    if [[ -n $stage ]]; then rm -rf -- "$stage"; fi
    if ((status)); then echo "Backup failed during $phase" >&2; fi
    exit "$status"
}
phase=preflight
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
echo 'Keep MCMS_SECRETS_KEY (including previous keys) and MCMS_DB_PASSWORD encrypted offline with this backup. Without the key, relay passwords and webhook secrets cannot be decrypted.' >&2
exec 9<"$shared"
flock -n 9 || die 'Another recovery operation is in progress'
mkdir -p -- "$output"
timestamp=$(date -u +%Y-%m-%dT%H:%M:%S+00:00)
stamp=$(date -u -d "$timestamp" +%Y%m%dT%H%M%SZ)
stage=$(mktemp -d -- "$output/.partial-XXXXXXXX")
dest=$output/mcms-$mode-$stamp-${stage##*-}
"${files[@]}" collect "$stage" "$shared" "$env_file" "$mode" "$policy"
if [[ -z $pg ]]; then pg=$("${dc[@]}" ps -q postgres 2>/dev/null); fi
[[ -n $pg ]] || die 'PostgreSQL is not running'
if [[ $mode == full ]]; then
    "${dc[@]}" config --format json 2>/dev/null | "${files[@]}" layout "$shared" "$stage/runtime.env" "$project" "$policy"
    "${files[@]}" network "$stage" "$project" backup
    docker image inspect caddy:2-alpine >/dev/null 2>&1
    stalwart=$("${dc[@]}" ps -aq stalwart 2>/dev/null)
    mounts=$(docker inspect -f '{{range .Mounts}}{{println .Name .Destination}}{{end}}' "$stalwart" 2>/dev/null)
    grep -Fxq "${project}_mail_config /etc/stalwart" <<<"$mounts"
    grep -Fxq "${project}_mail_data /var/lib/stalwart" <<<"$mounts"
    phase=quiesce
    for service in mcms stalwart; do
        cid=$("${dc[@]}" ps -aq "$service" 2>/dev/null)
        [[ -n $cid ]] || die "Missing $service container"
        running=$(docker inspect -f '{{.State.Running}}' "$cid")
        if [[ $running == true ]]; then
            restart=("$service" "${restart[@]}")
            "${dc[@]}" stop -t 120 "$service" >/dev/null 2>&1
        fi
        state=$(docker inspect -f '{{.State.Status}}:{{.State.ExitCode}}' "$cid")
        [[ $state == exited:0 || $state == exited:143 ]] || die "Unclean $service shutdown ($state); refusing backup"
    done
    phase=volumes
    for volume in mail_config mail_data; do
        docker run --rm --network none --entrypoint tar \
            --mount "type=volume,src=${project}_$volume,dst=/mail,readonly" \
            caddy:2-alpine --numeric-owner -czf - -C /mail . >"$stage/$volume.tar.gz" 2>/dev/null
    done
fi
phase='PostgreSQL snapshot and logical verification'
python3 -B "$here/recovery-db.py" snapshot "$stage" "$pg" mcms "$policy" "$mode" >"$stage/.snapshot"
if ((${#restart[@]})); then
    phase=restart
    "${dc[@]}" start "${restart[@]}" >/dev/null 2>&1
    restart=()
fi
phase=seal
"${files[@]}" seal "$stage" "$mode" "$timestamp"
mv -T -- "$stage" "$dest"
stage=
printf '%s\n' "$dest"
if [[ -n $retention ]]; then
    phase=retention
    "${files[@]}" prune "$output" "$mode" "$retention"
fi
