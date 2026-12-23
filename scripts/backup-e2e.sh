#!/bin/sh
# End-to-end test of the backup service: a throwaway project from the real
# docker-compose.yaml with only db, db-setup, certs and transmission up.
# backup takes a backup, the data is changed, restore puts it back. Then a
# corrupted backup must fail its check, and a backup must wait for the
# checkout's lock. Everything is removed on exit. Needs /dev/dri on the
# host: the volume copies use jellyfin's real definition, GPU included.
set -eu

cd "$(dirname "$0")/.."
root=$(pwd)

# Settings exported in the caller's shell would override the env file below.
unset COUNTRY_ISO PROVINCE CITY ORG_NAME LAN_DOMAIN LAN_IP CERTS_UID CERTS_GID \
	POSTGRES_PASSWORD AUTH_DB_PASSWORD SESSION_TTL \
	MEDIA_DIR MEDIA_UID MEDIA_GID RENDER_GID MEDIA_DB_PASSWORD JELLYFIN_USER JELLYFIN_PASSWORD \
	JELLYFIN_HWACCEL TRANSMISSION_USER TRANSMISSION_PASSWORD TRANSMISSION_PEER_PORT \
	TV_APP_DIR EXPENSER_DB_PASSWORD EXPENSER_APP_URL EXPENSER_LINK_SECRET EXPENSER_SMTP_HOST EXPENSER_GEMINI_API_KEY \
	BACKUP_AT BACKUP_KEEP COMPOSE_FILE COMPOSE_PROFILES

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

# The lock test holds the checkout's real lock, so nothing else may be using
# it: no deployer, and nobody holding it now (make up, a backup).
lockfile="$root/.deploy/lock"
deployer=$(docker ps --filter label=com.docker.compose.service=deployer --format '{{.Names}}')
[ -z "$deployer" ] || fail "a deployer is running ($deployer); stop it (make autodeploy-stop) first"
mkdir -p "$root/.deploy"
flock -n "$lockfile" true || fail "$lockfile is held (a deploy, make up, backup or restore is running)"

project=backup-e2e-$$
tmp=$(mktemp -d)
backups="$tmp/backups"
# What the backup service reads and writes, in the temp folder. The
# backup's own docker compose runs inside its container, so these are
# passed into it too (else it would use the real project and .env).
export COMPOSE_PROJECT_NAME="$project"
export BACKUP_DIR="$backups" DEPLOY_PUBLIC_DIR="$tmp/public" CERTS_DIR="$tmp/certs" TV_APP_DIR="$tmp/tv"
# As make backup runs it: as this user, with the Docker group.
AUTODEPLOY_DIR="$root"
AUTODEPLOY_UID=$(id -u)
AUTODEPLOY_GID=$(id -g)
DOCKER_GID=$(stat -c %g /var/run/docker.sock)
export AUTODEPLOY_DIR AUTODEPLOY_UID AUTODEPLOY_GID DOCKER_GID
mkdir -p "$backups" "$DEPLOY_PUBLIC_DIR" "$CERTS_DIR" "$TV_APP_DIR" "$tmp/media"
chmod 700 "$backups"
echo "not to be backed up" >"$tmp/media/media-marker"

cat >"$tmp/env" <<ENV
COUNTRY_ISO=BG
PROVINCE=E2E
CITY=E2E
ORG_NAME=E2E
LAN_DOMAIN=homeserver.lan
LAN_IP=127.0.0.1
CERTS_UID=$(id -u)
CERTS_GID=$(id -g)
POSTGRES_PASSWORD=e2e-root
AUTH_DB_PASSWORD=e2e-auth
MEDIA_DIR=$tmp/media
MEDIA_UID=$(id -u)
MEDIA_GID=$(id -g)
RENDER_GID=$(stat -c %g /dev/dri/renderD128 2>/dev/null || echo 109)
MEDIA_DB_PASSWORD=e2e-media
JELLYFIN_USER=media
JELLYFIN_PASSWORD=e2e-jellyfin
TRANSMISSION_USER=media
TRANSMISSION_PASSWORD=e2e-transmission
TRANSMISSION_PEER_PORT=51498
EXPENSER_DB_PASSWORD=e2e-expenser
EXPENSER_LINK_SECRET=e2e-link-secret-0123456789abcdefghijkl
ENV
set -a
# shellcheck disable=SC1091 # written just above
. "$tmp/env"
set +a

pass=""
for k in COMPOSE_PROJECT_NAME BACKUP_DIR DEPLOY_PUBLIC_DIR CERTS_DIR TV_APP_DIR $(sed 's/=.*//' "$tmp/env"); do
	pass="$pass -e $k"
done

compose() { docker compose -p "$project" --env-file "$tmp/env" "$@"; }
# backup runs the backup binary, as make backup does.
# shellcheck disable=SC2086 # pass is a list of flags
backup() { compose --profile backup run --rm -T $pass backup "$@"; }
sql() { compose exec -T db psql -U postgres -d auth -v ON_ERROR_STOP=1 -tAc "$1"; }
# in_transmission runs a command as root on transmission's volume (in a
# throwaway container, so it works whether transmission runs or not).
in_transmission() {
	e=$1
	shift
	compose run --rm --no-deps -T --user 0 --entrypoint "$e" transmission "$@"
}

holder=
cleanup() {
	if [ -n "$holder" ]; then kill "$holder" 2>/dev/null || true; fi
	compose --profile backup down -v --remove-orphans >/dev/null 2>&1 || true
	# down only removes the images of services it finds containers for.
	docker images -q --filter "reference=$project-*" | sort -u | xargs -r docker rmi >/dev/null 2>&1 || true
	# Transmission and the certs may leave files owned by other users.
	docker run --rm -v "$tmp:/t" alpine:3.20 rm -rf /t/media /t/certs >/dev/null 2>&1 || true
	rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

log="$tmp/log"
quiet() { "$@" >"$log" 2>&1 || { cat "$log" >&2; fail "$*"; }; }

# --- the stack ---------------------------------------------------------------
# The images are built first, as make up has on a real server: the backup
# copies volumes through each owner's image (android's too), and a build
# in the middle of a copy would print into the archive.
quiet compose --profile backup build -q backup certs android
quiet compose run --rm certs
quiet compose run --rm db-setup
quiet compose up -d --wait transmission

# 1. A known row in the auth database (its tables come from the auth
#    service, which isn't started, so a table of our own, owned by auth).
quiet sql "CREATE TABLE e2e_check (v text); ALTER TABLE e2e_check OWNER TO auth; INSERT INTO e2e_check VALUES ('before')"
# 2. A marker in transmission's config volume, as its own user.
uid=$(id -u)
gid=$(id -g)
quiet compose exec -T transmission sh -c "echo e2e >/config/e2e-marker && chown $uid:$gid /config/e2e-marker"

# --- 3. backup now -------------------------------------------------------------
quiet backup now
name=$(find "$backups" -mindepth 1 -maxdepth 1 -printf '%f\n')
[ "$(echo "$name" | wc -l)" = 1 ] || fail "backup: want one folder in $backups, got: $name"
echo "$name" | grep -Eqx '[0-9]{8}-[0-9]{6}' || fail "backup: unexpected folder in $backups: $name"
dir="$backups/$name"
[ -n "$(compose ps -q --status running transmission)" ] || fail "backup: transmission not started again"

# --- 4. layout, modes, no media --------------------------------------------------
for f in manifest.json postgres-db-globals.sql.gz postgres-db-auth.sql.gz postgres-db-media.sql.gz \
	postgres-db-expenser.sql.gz volume-ca.tar.gz volume-jellyfin.tar.gz volume-transmission.tar.gz volume-tv-key.tar.gz; do
	[ -s "$dir/$f" ] || fail "backup: $f missing"
done
[ "$(stat -c %a "$backups")" = 700 ] || fail "backup: $backups is $(stat -c %a "$backups"), want 700"
[ "$(stat -c %a "$dir")" = 700 ] || fail "backup: $dir is $(stat -c %a "$dir"), want 700"
for f in "$dir"/*; do
	[ "$(stat -c %a "$f")" = 600 ] || fail "backup: $f is $(stat -c %a "$f"), want 600"
	[ "$(stat -c %u "$f")" = "$uid" ] || fail "backup: $f is owned by $(stat -c %u "$f"), want $uid"
done
for f in "$dir"/volume-*.tar.gz; do
	list=$(tar tzf "$f") || fail "backup: $f is not a readable archive"
	if echo "$list" | grep -q media-marker; then fail "backup: $f holds media from MEDIA_DIR"; fi
done
tar tzf "$dir/volume-transmission.tar.gz" | grep -qx './e2e-marker' || fail "backup: the transmission marker is not in its archive"
grep -q '"result": "ok"' "$DEPLOY_PUBLIC_DIR/backup.json" || fail "backup: backup.json does not say ok"
echo "backup: ok"

# --- 5.-7. change the data, restore, check it is back ----------------------------
quiet sql "UPDATE e2e_check SET v = 'after'"
quiet compose exec -T transmission rm /config/e2e-marker
out=$(backup restore --verify-only 2>"$log") || { cat "$log" >&2; fail "restore: --verify-only failed on a good backup"; }
[ "${out%% *}" = "$name" ] || fail "restore: --verify-only picked '$out', want $name"
quiet backup restore "$name"
[ "$(sql 'SELECT v FROM e2e_check')" = before ] || fail "restore: the row is not back"
owner=$(in_transmission stat -c %u:%g /config/e2e-marker 2>"$log") || { cat "$log" >&2; fail "restore: the marker is not back"; }
[ "$owner" = "$uid:$gid" ] || fail "restore: the marker is owned by $owner, want $uid:$gid"
echo "restore: ok"

# --- 8. a flipped byte fails the check -------------------------------------------
f="$dir/volume-ca.tar.gz"
byte=$(od -An -tu1 -j 20 -N 1 "$f" | tr -d ' ')
# shellcheck disable=SC2059 # the format is the byte
printf "$(printf '\\%03o' $((byte ^ 1)))" | dd of="$f" bs=1 seek=20 conv=notrunc status=none
if out=$(backup restore --verify-only "$name" 2>&1); then fail "verify: a corrupted backup passed: $out"; fi
echo "$out" | grep -q 'volume-ca.tar.gz does not match' || fail "verify: unexpected error: $out"
echo "verify: ok"

# --- 9. backup waits for the checkout's lock -------------------------------------
# The holder notes the time just before it lets go.
flock "$lockfile" sh -c "sleep 5; date +%s >'$tmp/released'" &
holder=$!
for _ in $(seq 50); do
	flock -n "$lockfile" true || break
	sleep 0.1
done
if flock -n "$lockfile" true; then fail "lock: the holder never took $lockfile"; fi
start=$(date +%s)
quiet backup now
took=$(($(date +%s) - start))
wait "$holder"
holder=
[ "$took" -ge 4 ] || fail "lock: backup now took ${took}s, so it didn't wait for the lock"
# The backup's name is when it began, after it got the lock.
newest=$(find "$backups" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort | tail -1)
[ "$newest" != "$name" ] || fail "lock: no new backup"
began=$(date -u -d "$(echo "$newest" | sed 's/^\(........\)-\(..\)\(..\)\(..\)$/\1 \2:\3:\4/')" +%s)
[ "$began" -ge "$(cat "$tmp/released")" ] || fail "lock: backup $newest began before the lock was released"
echo "lock: ok"

echo "backup e2e: ok"
