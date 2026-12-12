.PHONY: run build test test-race lint format docker-up docker-down

run: build
	./bin/gateway

build:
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
