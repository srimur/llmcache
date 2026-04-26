.PHONY: build test fmt vet tidy clean run

BINARY := bin/llmcache

build:
	@mkdir -p bin
	go build -trimpath -ldflags="-s -w" -o $(BINARY) ./cmd/llmcache

test:
	go test ./...

fmt:
	gofmt -s -w .

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf bin

run: build
	./$(BINARY) --upstream https://api.anthropic.com

check: fmt vet test
