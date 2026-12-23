# --- Build ---
FROM golang:1.27-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/backup ./cmd/backup

# --- Run: the docker CLI (with compose), git and the time zones ---
FROM docker:29-cli@sha256:4e60c31615e83523afbb59773b25d055c0da9edcd5f80a4c6a6eebad49de1a25
RUN apk add --no-cache git tzdata
ENV HOME=/tmp
# The checkout belongs to the host user; git refuses it otherwise.
RUN git config --global safe.directory '*'
COPY --from=builder /out/backup /usr/local/bin/backup
ENTRYPOINT ["backup"]
CMD ["run"]
