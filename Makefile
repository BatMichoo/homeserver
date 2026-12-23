# Shortcuts for running the home server. Settings come from .env (see
# .env.template).

SHELLCHECK := $(shell command -v shellcheck 2>/dev/null || echo docker run --rm -v "$(CURDIR)":/mnt -w /mnt koalaman/shellcheck-alpine:v0.10.0 shellcheck)

# How to run compose (make smoke points it at a throwaway project). When
# the deployer holds services on their previous version, its override file
# is included, so `make up` doesn't start a held-back version.
OVERRIDE := .deploy/override.yaml
COMPOSE ?= docker compose $(if $(wildcard $(OVERRIDE)),-f docker-compose.yaml -f $(OVERRIDE))

# Where the certificate goes (compose reads CERTS_DIR too). Created here
# rather than by Docker, so it belongs to you and make clean can empty it.
CERT_FOLDER := $(or $(CERTS_DIR),nginx/certs)
KEY_FILE := $(CERT_FOLDER)/homeserver.lan.key
CRT_FILE := $(CERT_FOLDER)/homeserver.lan.crt

# reload_nginx makes a running nginx load the certificate from disk.
reload_nginx = if [ -n "$$($(COMPOSE) ps -q --status running nginx)" ]; then $(COMPOSE) exec -T nginx nginx -s reload -c /etc/nginx/main/nginx.conf; fi

.PHONY: up down check test smoke theme certs renew-certs ca-backup ca-restore app-backup app-restore android-test clean \
	autodeploy autodeploy-stop autodeploy-logs deploy-e2e deploy-selfupdate-e2e \
	autobackup autobackup-stop autobackup-logs backup restore backup-e2e

# The shared look (github.com/BatMichoo/theme) the dashboard uses. Its files
# are copied into www/html/theme/ and committed; `make theme` refreshes them
# after changing this version.
THEME_VERSION := v0.3.0
THEME_FILES := css/tokens.css css/theme.css css/mobile.css css/tablet.css js/theme.js js/remote.js

# up starts everything (issuing the certificate first if needed).
# up and down take the deployer's lock, so they never run in the middle of
# a deploy (and wait up to 10 minutes for one to finish).
LOCK := flock -w 600 .deploy/lock

# The TV app's output folder (TV_APP_DIR in .env, else .deploy/tv), made here
# so it belongs to you, like .deploy/public.
TV_FOLDER = $$(v=$$(sed -n 's/^TV_APP_DIR=//p' .env 2>/dev/null | tail -1 | tr -d "\"'"); echo "$${v:-.deploy/tv}")

# The media folder (MEDIA_DIR in .env, else ./media-data). Its folders are
# made here, so they belong to you rather than to Docker's root.
MEDIA_FOLDER = $$(v=$$(sed -n 's/^MEDIA_DIR=//p' .env 2>/dev/null | tail -1 | tr -d "\"'"); echo "$${v:-./media-data}")

up:
	@mkdir -p $(CERT_FOLDER) .deploy/public
	@d=$(TV_FOLDER); mkdir -p "$$d"
	@d=$(MEDIA_FOLDER); mkdir -p "$$d/downloads" "$$d/library/Movies" "$$d/library/Shows"
	$(LOCK) $(COMPOSE) up -d --build

down:
	@mkdir -p .deploy
	$(LOCK) $(COMPOSE) down

# check validates the scripts and configuration without starting anything.
# nginx -t runs against a throwaway certificate.
check:
	$(SHELLCHECK) certs/issue-certs.sh db/setup.sh scripts/*.sh android/builder/*.sh
	docker compose --env-file .env.template config -q
	scripts/check-sites.sh nginx/sites/*.conf scripts/smoke/whoami.conf
	@test -z "$$(gofmt -l auth deploy backup)" || { gofmt -l auth deploy backup; echo "run gofmt on the files above"; exit 1; }
	cd auth && go vet ./...
	cd deploy && go vet ./...
	cd backup && go vet ./...
	docker compose --profile backup --env-file .env.template config --format json | (cd deploy && go run ./cmd/deploy lint --project-dir "$(CURDIR)")
	@tmp=$$(mktemp -d) && trap 'rm -rf "$$tmp"' EXIT && \
	openssl req -x509 -newkey rsa:2048 -noenc -days 1 -subj /CN=check \
		-keyout "$$tmp/homeserver.lan.key" -out "$$tmp/homeserver.lan.crt" 2>/dev/null && \
	cp "$$tmp/homeserver.lan.crt" "$$tmp/rootCA.crt" && chmod 644 "$$tmp"/* && \
	docker run --rm \
		-v "$(CURDIR)/nginx/main:/etc/nginx/main:ro" \
		-v "$(CURDIR)/nginx/sites:/etc/nginx/sites:ro" \
		-v "$(CURDIR)/nginx/snippets:/etc/nginx/snippets:ro" \
		-v "$(CURDIR)/nginx/templates:/etc/nginx/templates:ro" \
		-e HTTPS_PORT=443 -e LAN_DOMAIN=homeserver.lan \
		-v "$$tmp:/etc/nginx/certs:ro" \
		--add-host auth:127.0.0.1 \
		nginx:stable-alpine nginx -t -c /etc/nginx/main/nginx.conf

# test runs the auth service's Go tests against a throwaway Postgres (the
# container is started with --rm, so stopping it removes it).
TEST_DB := homeserver-auth-test
test:
	@docker stop $(TEST_DB) >/dev/null 2>&1 || true
	@docker run -d --rm --name $(TEST_DB) -e POSTGRES_PASSWORD=test -p 127.0.0.1:55433:5432 postgres:16-alpine >/dev/null
	@trap 'docker stop $(TEST_DB) >/dev/null' EXIT; \
	for i in $$(seq 30); do docker exec $(TEST_DB) pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 && break; sleep 1; done; \
	cd auth && TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:55433/postgres?sslmode=disable' go test -race -count=1 ./...
	cd deploy && go test -race -count=1 ./...
	cd backup && go test -race -count=1 ./...

# deploy-e2e runs the deployer for real on a small fixture project.
deploy-e2e:
	scripts/deploy-e2e.sh

# deploy-selfupdate-e2e runs the deployer image in Docker on a fixture
# project and checks it replaces itself (and comes back from a broken
# version). Takes a few minutes.
deploy-selfupdate-e2e:
	scripts/deploy-selfupdate-e2e.sh

# backup-e2e takes a backup of a throwaway project and restores it, and
# checks a corrupted backup is refused and a backup waits for the lock.
backup-e2e:
	scripts/backup-e2e.sh

# theme copies the theme's files at THEME_VERSION into www/html/theme/.
theme:
	@for f in $(THEME_FILES); do \
		mkdir -p "www/html/theme/$$(dirname $$f)" && \
		curl -fsSL "https://raw.githubusercontent.com/BatMichoo/theme/$(THEME_VERSION)/static/$$f" -o "www/html/theme/$$f" || exit 1; \
	done
	@echo "$(THEME_VERSION)" > www/html/theme/VERSION
	@echo "Copied theme $(THEME_VERSION) into www/html/theme/."

# smoke runs the whole stack under a throwaway project and checks it.
smoke:
	scripts/smoke.sh

# TLS certificates are made in the certs container (see certs/issue-certs.sh)
# from LAN_DOMAIN and LAN_IP in .env. `docker compose up` runs it too, so
# these targets are for doing it by hand.

# certs issues the certificate if it is missing, expiring or out of date,
# and has nginx load it.
certs:
	@mkdir -p $(CERT_FOLDER)
	$(COMPOSE) run --rm --build certs
	@$(reload_nginx)

# renew-certs issues a new certificate now and has nginx load it.
renew-certs:
	@mkdir -p $(CERT_FOLDER)
	$(COMPOSE) run --rm --build -e FORCE=1 certs
	@$(reload_nginx)

# ca-backup saves the home CA (keep it private: it can sign any site).
ca-backup:
	$(COMPOSE) build -q certs
	$(COMPOSE) run --rm -T --entrypoint tar certs czf - -C /ca . > ca-backup.tgz
	@chmod 600 ca-backup.tgz
	@echo "Saved the home CA to ca-backup.tgz; keep it somewhere safe and private."

# ca-restore puts a ca-backup.tgz back (e.g. on a new server), so devices
# that trust the old CA keep working.
ca-restore:
	$(COMPOSE) build -q certs
	$(COMPOSE) run --rm -T --entrypoint tar certs xzf - -C /ca < ca-backup.tgz
	@echo "Restored the home CA; run make certs to issue a certificate from it (nginx reloads it)."

# app-backup saves the TV app's signing key (keep it private; without it
# installed copies can't be updated, since Android refuses a different key).
app-backup:
	$(COMPOSE) build -q android
	$(COMPOSE) run --rm -T --no-deps --user builder --entrypoint tar android czf - -C /data . > app-backup.tgz
	@chmod 600 app-backup.tgz
	@echo "Saved the TV app's key to app-backup.tgz; keep it somewhere safe and private."

# app-restore puts an app-backup.tgz back (e.g. on a new server). The android
# service is stopped meanwhile so it can't build with half a keystore. The
# builder's state is replaced, not merged, and the recorded input hash is
# dropped, so the next pass rebuilds and re-signs the app with the restored
# key even when nothing else changed (otherwise the APK signed with the other
# key would count as up to date). The current key may be the only good one
# (losing it means uninstalling the app on every device), so nothing in /data
# is touched until the archive has listed cleanly, holds both keystore files
# and has extracted completely into a temp dir inside /data; only then is the
# old state swapped out. The same container is started again if it was
# running, whether the restore worked or not (by id: `compose start` would
# re-check its dependencies).
app-restore:
	@test -s app-backup.tgz || { echo "app-backup.tgz is missing"; exit 1; }
	$(COMPOSE) build -q android
	@running=$$($(COMPOSE) ps -q --status running android); \
	$(COMPOSE) stop android && \
	$(COMPOSE) run --rm -T --no-deps --user builder --entrypoint sh android -c '\
		cat >/tmp/restore.tgz || exit 1; \
		gzip -t /tmp/restore.tgz && tar tzf /tmp/restore.tgz >/tmp/restore.list || { echo "app-backup.tgz is not a readable archive; the current key was left alone" >&2; exit 1; }; \
		for f in keystore.p12 keystore.pass; do \
			sed "s|^\./||" /tmp/restore.list | grep -qx "$$f" || { echo "app-backup.tgz has no $$f; the current key was left alone" >&2; exit 1; }; \
		done; \
		rm -rf /data/.restore.new; \
		mkdir /data/.restore.new && tar xzf /tmp/restore.tgz -C /data/.restore.new || { rm -rf /data/.restore.new; echo "extracting app-backup.tgz failed; the current key was left alone" >&2; exit 1; }; \
		find /data -mindepth 1 -maxdepth 1 ! -name .restore.new -exec rm -rf {} + && \
		find /data/.restore.new -mindepth 1 -maxdepth 1 -exec mv {} /data/ \; && \
		rmdir /data/.restore.new && rm -f /data/inputs.sha256' < app-backup.tgz; \
	rc=$$?; \
	if [ -n "$$running" ]; then docker start $$running >/dev/null; fi; \
	exit $$rc
	@echo "Restored the TV app's key; the next build signs with it (make up, or now if android was running)."

# android-test builds the builder image, then runs the app's Gradle tests
# (with a test CA) and the build loop's tests inside it, as the builder user
# like the real loop (the image itself starts as root). /src in the image is
# a copy, hence the rebuild. The volume keeps Gradle's downloads between runs.
android-test:
	docker build -q -t hs-android-test android
	docker run --rm --user builder -v hs-android-test-gradle:/cache/gradle --entrypoint sh hs-android-test -c '\
		gradle --no-daemon test \
			-PlanDomain=homeserver.lan -PhttpsPort=443 -PhttpPort=80 \
			-PcaFile=/src/app/src/test/resources/ca.pem -PversionCode=1 -PversionName=test && \
		sh /src/builder/test-build-loop.sh'

# clean removes the server certificate; the home CA (ca-data volume) stays.
clean:
	@rm -f $(KEY_FILE) $(CRT_FILE)
	@echo "Removed the server certificate."

# --- Auto-deploy: deploy main once CI passes (see deploy/ and the README) ---
AUTODEPLOY_ENV := AUTODEPLOY_DIR=$(CURDIR) \
	AUTODEPLOY_UID=$$(id -u) AUTODEPLOY_GID=$$(id -g) \
	DOCKER_GID=$$(stat -c %g /var/run/docker.sock)

autodeploy:
	@mkdir -p .deploy/public
	@d=$(TV_FOLDER); mkdir -p "$$d"
	$(AUTODEPLOY_ENV) docker compose --profile autodeploy up -d --build deployer

autodeploy-stop:
	$(AUTODEPLOY_ENV) docker compose --profile autodeploy stop deployer

autodeploy-logs:
	docker compose --profile autodeploy logs -f deployer

# --- Backups: every night, opt-in (see backup/ and the README) ---
# The backup service runs as you with the Docker group, like the deployer.
BACKUP_ENV := $(AUTODEPLOY_ENV)
BACKUP_RUN := $(BACKUP_ENV) $(COMPOSE) --profile backup run --rm -T backup

# The backup folder (BACKUP_DIR in .env, else ./backups), made here so it
# belongs to you, and private (it holds the home CA's key).
BACKUP_FOLDER = $$(v=$$(sed -n 's/^BACKUP_DIR=//p' .env 2>/dev/null | tail -1 | tr -d "\"'"); echo "$${v:-./backups}")
make_backup_folder = d=$(BACKUP_FOLDER); mkdir -p "$$d" .deploy/public && chmod 700 "$$d"

autobackup:
	@$(make_backup_folder)
	$(BACKUP_ENV) $(COMPOSE) --profile backup up -d --build backup

autobackup-stop:
	$(BACKUP_ENV) $(COMPOSE) --profile backup stop backup

autobackup-logs:
	$(BACKUP_ENV) $(COMPOSE) --profile backup logs -f backup

# backup takes one backup now, whether or not make autobackup is on.
backup:
	@$(make_backup_folder)
	$(BACKUP_ENV) $(COMPOSE) --profile backup build -q backup
	$(BACKUP_RUN) now

# restore puts a backup back: BACKUP=<name> (default the newest), PART=db
# or a snapshot name (default everything), YES=1 to skip the question. The
# backup is checked first; nothing changes if it doesn't check out. make up
# starts the services again only when the restore worked, and nginx then
# loads the certificate make up issued (a restored CA needs a new one).
restore:
	@$(make_backup_folder)
	$(BACKUP_ENV) $(COMPOSE) --profile backup build -q backup
	@out=$$($(BACKUP_RUN) restore --verify-only $(if $(PART),--part $(PART)) $(BACKUP) </dev/null) || exit 1; \
	name=$${out%% *}; \
	if [ "$(YES)" != 1 ]; then \
		printf 'This replaces the current data with backup %s. Type yes to go on: ' "$$name"; \
		read -r answer; \
		[ "$$answer" = yes ] || { echo "Nothing restored."; exit 1; }; \
	fi; \
	$(BACKUP_RUN) restore $(if $(PART),--part $(PART)) "$$name" || { \
		echo "Restore failed: services are stopped and data may be partly restored. Fix the cause and run make restore again, or make up to start as is."; \
		exit 1; \
	}
	$(MAKE) up
	@$(reload_nginx)
