BIN      := bin
ADDR     ?= 127.0.0.1:5433
DATA     ?= ./data

.PHONY: all build run client test cover lint fmt fmt-check tidy clean

all: fmt lint test build

build: ## Compile monedb (server) and monesql (client) into ./bin
	go build -o $(BIN)/monedb ./cmd/monedb
	go build -o $(BIN)/monesql ./cmd/monesql

run: ## Start the server
	go run ./cmd/monedb -addr $(ADDR) -data $(DATA)

client: ## Start the interactive client
	go run ./cmd/monesql -addr $(ADDR)

test: fmt ## Format, then run tests with the race detector
	go test -race ./...

cover: ## Tests + HTML coverage report
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

lint: fmt ## Format, then run golangci-lint
	golangci-lint run ./...

fmt: ## Auto-format all Go files (indentation, spacing)
	gofmt -s -w .

fmt-check: ## Fail if some file is not formatted (for CI)
	@test -z "$$(gofmt -s -l .)" || (echo 'Not formatted:'; gofmt -s -l .; exit 1)

tidy:
	go mod tidy

clean:
	rm -rf $(BIN) $(DATA) coverage.out coverage.html
