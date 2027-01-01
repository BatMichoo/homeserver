# Issues nginx's TLS certificate from a private home certificate authority.
# Runs once per `docker compose up` (nginx waits for it) and exits.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

RUN apk add --no-cache openssl

# The script is executable in git (mode 755) and COPY keeps that mode.
COPY issue-certs.sh /usr/local/bin/issue-certs

ENTRYPOINT ["issue-certs"]
