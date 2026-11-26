BIN      := bin
ADDR     ?= 127.0.0.1:5433
DATA     ?= ./data

.PHONY: all build run client test cover lint fmt tidy clean

all: fmt lint test build

build: ## Compile monedb (server) and monesql (client) into ./bin
	go build -o $(BIN)/monedb ./cmd/monedb
	go build -o $(BIN)/monesql ./cmd/monesql

run: ## Start the server
	go run ./cmd/monedb -addr $(ADDR) -data $(DATA)

client: ## Start the interactive client
	go run ./cmd/monesql -addr $(ADDR)

test: ## Run tests with the race detector
	go test -race ./...

cover: ## Tests + HTML coverage report
	go test -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html

lint:
	golangci-lint run ./...

fmt:
	gofmt -s -w .

tidy:
	go mod tidy

clean:
	rm -rf $(BIN) $(DATA) coverage.out coverage.html
