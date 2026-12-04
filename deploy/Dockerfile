# --- Build ---
FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/deploy ./cmd/deploy

# --- Run: the docker CLI (with compose) and git ---
FROM docker:29-cli@sha256:4e60c31615e83523afbb59773b25d055c0da9edcd5f80a4c6a6eebad49de1a25
RUN apk add --no-cache git
COPY --from=builder /out/deploy /usr/local/bin/deploy
ENV HOME=/tmp
ENTRYPOINT ["deploy"]
CMD ["run"]
