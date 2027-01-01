.PHONY: build test

build:
	go build -o bin/sonarqube .
	# The manifest next to the binary, for kigumi validate.
	bin/sonarqube --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
