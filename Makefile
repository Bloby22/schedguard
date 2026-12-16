.PHONY: build test vet fmt check example

build:
	go build -o schedguard ./cmd/schedguard

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -l .

check: fmt vet test

example: build
	./schedguard scan examples --tz Europe/Prague --from 2026-01-01; test $$? -eq 1
