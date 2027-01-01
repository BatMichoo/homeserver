# --- Build ---
FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/deploy ./cmd/deploy

# --- Run: the docker CLI (with compose) and git ---
FROM docker:29-cli@sha256:cc8dfc3346c62e18fef4a763004e6a4a09edbe23c2796b5a531bc416fea27439
RUN apk add --no-cache git
COPY --from=builder /out/deploy /usr/local/bin/deploy
ENV HOME=/tmp
ENTRYPOINT ["deploy"]
CMD ["run"]
