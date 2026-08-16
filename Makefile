GO ?= go
VERSION ?= dev
LDFLAGS = -s -w -X main.version=$(VERSION)

BIN = bin/opencode-zen-proxy

.PHONY: build cross run test docker docker-up docker-down docker-logs fmt vet clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN) ./cmd/opencode-zen-proxy

cross:
	GOOS=linux  GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN)-linux-amd64 ./cmd/opencode-zen-proxy
	GOOS=linux  GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BIN)-linux-arm64 ./cmd/opencode-zen-proxy
	@echo "built: $(BIN)-linux-amd64 $(BIN)-linux-arm64 (Termux: arm64)"

run: build
	./$(BIN)

test:
	$(GO) vet ./...
	$(GO) test ./...

fmt:
	gofmt -w .

docker:
	docker build -t opencode-zen-proxy:latest .

docker-up:
	docker compose up -d --build

docker-down:
	docker compose down

docker-logs:
	docker logs -f opencode-zen-proxy

clean:
	rm -rf bin