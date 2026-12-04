# Issues nginx's TLS certificate from a private home certificate authority.
# Runs once per `docker compose up` (nginx waits for it) and exits.
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

RUN apk add --no-cache openssl

# The script is executable in git (mode 755) and COPY keeps that mode.
COPY issue-certs.sh /usr/local/bin/issue-certs

ENTRYPOINT ["issue-certs"]
