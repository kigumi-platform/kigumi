.PHONY: build test vet

build:
	CGO_ENABLED=0 go build -o bin/kigumi ./cmd/kigumi

test:
	go test ./...

vet:
	go vet ./...
