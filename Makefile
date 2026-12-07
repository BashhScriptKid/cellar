GO ?= go

# Static, stripped, path-independent: same commit builds to the same bytes.
RELEASE_FLAGS = -trimpath -ldflags="-s -w"

.PHONY: build debug test vet fmt clean install

build:
	CGO_ENABLED=0 $(GO) build $(RELEASE_FLAGS) -o cellar .

# Unstripped build: keeps DWARF and symbols, so dlv and `go tool nm` work.
debug:
	$(GO) build -o cellar .

test:
	$(GO) test ./... -race -shuffle=on

vet:
	$(GO) vet ./...

fmt:
	gofmt -l -w .

clean:
	rm -f cellar

install: build
	install -Dm755 cellar $(HOME)/.local/bin/cellar
