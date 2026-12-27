.PHONY: build test

build:
	go build -o bin/permission-rbac .
	# The manifest next to the binary, for kigumi validate.
	bin/permission-rbac --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
