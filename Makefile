# Build and check uBixBellwether. CI runs `make check` in the Go image.
GO_DIRS := cmd internal

.PHONY: build test vet fmt-check check

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w' -o bin/bellwether ./cmd/bellwether

test:
	go test -race ./...

vet:
	go vet ./...

fmt-check:
	@out=$$(gofmt -l $(GO_DIRS)); test -z "$$out" || { echo "gofmt needed:"; echo "$$out"; exit 1; }

check: fmt-check vet test
