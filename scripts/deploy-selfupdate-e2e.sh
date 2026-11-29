#!/bin/sh
# End-to-end test of the deployer updating itself: a throwaway git project
# with a copy of deploy/ and a compose file holding a "web" service and
# the deployer service (as in the real docker-compose.yaml), a local
# "remote", and the real deployer image running in Docker (CI off,
# checking every minute). Round 1 pushes a change to deploy/ and expects
# the deployer to swap itself for the new version; round 2 pushes a
# deployer that can't start and expects the previous one back. Everything
# is removed on exit. Takes a few minutes (checks are on the minute).
set -eu

cd "$(dirname "$0")/.."
root=$(pwd)
tmp=$(mktemp -d)
bare="$tmp/remote.git"
work="$tmp/work"     # where "commits are pushed from"
server="$tmp/server" # the deployer's checkout
project=hs-selfupdate-e2e

AUTODEPLOY_DIR=$server
AUTODEPLOY_UID=$(id -u)
AUTODEPLOY_GID=$(id -g)
DOCKER_GID=$(stat -c %g /var/run/docker.sock)
E2E_REMOTE=$bare
export AUTODEPLOY_DIR AUTODEPLOY_UID AUTODEPLOY_GID DOCKER_GID E2E_REMOTE
export GIT_AUTHOR_NAME=e2e GIT_AUTHOR_EMAIL=e2e@example.invalid
export GIT_COMMITTER_NAME=e2e GIT_COMMITTER_EMAIL=e2e@example.invalid

compose() { (cd "$server" && docker compose --profile autodeploy "$@"); }

cleanup() {
	status=$?
	if [ "$status" != 0 ] && [ -d "$server" ]; then
		echo "--- deployer logs:" >&2
		compose logs --no-color --tail 60 deployer >&2 2>/dev/null || true
		docker logs "$project-deployer-update" >&2 2>/dev/null || true
		echo "--- state events:" >&2
		grep -o '"Kind":"[a-z-]*"\|"Message":"[^"]*"' "$server/.deploy/state.json" >&2 2>/dev/null || true
	fi
	docker rm -f "$project-deployer-update" >/dev/null 2>&1 || true
	if [ -d "$server" ]; then
		compose down -v --rmi all --remove-orphans >/dev/null 2>&1 || true
	fi
	docker image rm "$project-deployer:previous" >/dev/null 2>&1 || true
	rm -rf "$tmp"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

# The fixture: deploy/ copied as it is in this checkout, a web service, and
# the deployer service as the real compose file has it (plus the local
# remote, CI off, one-minute checks and a short wait for the new deployer).
mkdir -p "$work"
tar -C "$root" --exclude=./deploy/testdata -cf - ./deploy | tar -C "$work" -xf -
cat >"$work/docker-compose.yaml" <<'EOF'
name: hs-selfupdate-e2e
services:
  web:
    image: alpine:3.20
    command: ["sleep", "infinity"]
    init: true
  deployer:
    profiles: [autodeploy]
    build:
      context: ./deploy
    restart: unless-stopped
    stop_grace_period: 1m
    user: "${AUTODEPLOY_UID:-1000}:${AUTODEPLOY_GID:-1000}"
    group_add:
      - "${DOCKER_GID:-999}"
    working_dir: ${AUTODEPLOY_DIR:-/autodeploy-dir-unset}
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ${AUTODEPLOY_DIR:-/autodeploy-dir-unset}:${AUTODEPLOY_DIR:-/autodeploy-dir-unset}
      - ${E2E_REMOTE:-/e2e-remote-unset}:${E2E_REMOTE:-/e2e-remote-unset}:ro
    environment:
      DEPLOY_REPO: e2e/e2e
      DEPLOY_REMOTE: file://${E2E_REMOTE:-/e2e-remote-unset}
      DEPLOY_CI: "off"
      DEPLOY_INTERVAL: 1m
      DEPLOY_SELF_UPDATE: "on"
      DEPLOY_SELF_UPDATE_WAIT: 45s
      AUTODEPLOY_DIR: ${AUTODEPLOY_DIR:-/autodeploy-dir-unset}
      AUTODEPLOY_UID: ${AUTODEPLOY_UID:-1000}
      AUTODEPLOY_GID: ${AUTODEPLOY_GID:-1000}
      DOCKER_GID: ${DOCKER_GID:-999}
      E2E_REMOTE: ${E2E_REMOTE:-/e2e-remote-unset}
EOF

# The deployer's own files, ignored as in the real checkout.
printf '.deploy/\nbackups/\n' >"$work/.gitignore"

git init -q --bare -b main "$bare"
git -C "$work" init -q -b main
git -C "$work" add -A
git -C "$work" commit -qm "first"
git -C "$work" remote add origin "$bare"
git -C "$work" push -q origin main
git clone -q "$bare" "$server"
mkdir -p "$server/.deploy/public"

echo "starting the deployer (builds its image)"
compose up -d --build web deployer >"$tmp/up.log" 2>&1 || { cat "$tmp/up.log" >&2; fail "the fixture doesn't start"; }

push() {
	git -C "$work" add -A
	git -C "$work" commit -qm "$1"
	git -C "$work" push -q origin main
}
image() { docker inspect --format '{{.Image}}' "$(compose ps -q deployer)"; }
events() { grep -o '"Kind":"[a-z-]*"' "$server/.deploy/state.json" 2>/dev/null | cut -d'"' -f4; }
# wait_event K N: wait up to N seconds for an event of kind K.
wait_event() {
	i=0
	until events | grep -qx "$1"; do
		i=$((i + 5))
		[ "$i" -le "$2" ] || return 1
		sleep 5
	done
}
# wait_count K C N: wait up to N seconds for C events of kind K.
wait_count() {
	i=0
	until [ "$(events | grep -cx "$1")" -ge "$2" ]; do
		i=$((i + 5))
		[ "$i" -le "$3" ] || return 1
		sleep 5
	done
}

first=$(image)

# 1. A change to deploy/: deployed, then the deployer swaps itself.
echo "// e2e: a change to the deployer" >>"$work/deploy/cmd/deploy/main.go"
push "deployer v2"
wait_event deployer-updating 200 || fail "round 1: the deployer didn't start updating itself"
wait_event deployer-updated 300 || fail "round 1: the new deployer wasn't recorded as running"
second=$(image)
[ "$second" != "$first" ] || fail "round 1: still on the first image"
[ "$(docker inspect --format '{{.State.Status}}' "$(compose ps -q deployer)")" = running ] || fail "round 1: deployer not running"
echo "round 1 (deployer updates itself): ok"

# 2. A deployer that can't start: the previous one comes back.
sed -i 's/^CMD \["run"\]/CMD ["no-such-command"]/' "$work/deploy/Dockerfile"
push "broken deployer"
wait_count deployer-updating 2 200 || fail "round 2: the deployer didn't start updating itself"
wait_event deployer-update-failed 400 || fail "round 2: the failed update wasn't recorded"
[ "$(image)" = "$second" ] || fail "round 2: not back on the previous deployer"
grep -q '"last_result": "deployer-update-failed"' "$server/.deploy/public/status.json" ||
	fail "round 2: status doesn't show the failed update"
echo "round 2 (broken deployer, previous one back): ok"

echo "self-update e2e: ok"
