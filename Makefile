GO ?= go
SWIFT ?= swift

.PHONY: build test check macos app clean

build:
	mkdir -p bin
	$(GO) build -o bin/releaseplane ./cmd/releaseplane

test:
	$(GO) test ./...

macos:
	cd apps/macos && $(SWIFT) build

app:
	GO=$(GO) ./scripts/build-macos-app.sh

check: test
	$(GO) vet ./...
	cd apps/macos && $(SWIFT) test

clean:
	rm -rf bin apps/macos/.build
