.PHONY: benchmark-build reliability mock run build test test-race lint format docker-up docker-down

run: build
	./bin/gateway

mock:
	go run ./cmd/mock-provider

build:
	go build -trimpath -o bin/mock-provider ./cmd/mock-provider
	go build -trimpath -o bin/gateway ./cmd/gateway

test:
	go test ./...

test-race:
	go test -race ./...

lint:
	go vet ./...
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run ./...

format:
	go fmt ./...

docker-up:
	docker compose up --build --detach --wait

docker-down:
	docker compose down


benchmark-build: build
	go build -trimpath -o bin/benchload ./cmd/benchload

reliability:
	./scripts/check-reliability.sh
