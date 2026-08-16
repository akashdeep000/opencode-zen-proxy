ARG GO_VERSION=1.24
FROM golang:${GO_VERSION} AS builder

WORKDIR /app

COPY go.mod /app/
COPY . /app/
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o app ./cmd/opencode-zen-proxy

FROM alpine:3.20

RUN apk add --no-cache ca-certificates && adduser -D -u 1000 app

WORKDIR /app
COPY --from=builder /app/app /app/

USER app
EXPOSE 8787
ENTRYPOINT ["/app/app"]