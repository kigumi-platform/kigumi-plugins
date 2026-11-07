.PHONY: build test

build:
	go build -o bin/workflow-dagu .

test:
	go vet ./...
	go test -race ./...
