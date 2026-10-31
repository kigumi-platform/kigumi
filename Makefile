.PHONY: build test vet

build:
	go build -o bin/kigumi ./cmd/kigumi

test:
	go test ./...

vet:
	go vet ./...
