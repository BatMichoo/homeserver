# --- Build ---
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/auth ./cmd/auth

# --- Run ---
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
COPY --from=builder /out/auth /usr/local/bin/auth
# Templates, translations, theme files and migrations are built into the
# binary, so nothing else is copied.
RUN addgroup -S app && adduser -S -G app -H app
USER app
EXPOSE 8080
CMD ["auth"]
