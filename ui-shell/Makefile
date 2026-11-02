.PHONY: build test

build:
	go build -o bin/ui-shell .

test:
	go vet ./...
	go test -race ./...
