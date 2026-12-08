GO ?= go

# Static, stripped, path-independent: same commit builds to the same bytes.
RELEASE_FLAGS = -trimpath -ldflags="-s -w"

.PHONY: build debug test vet fmt clean install probe

# The NT object probe is a 19 KB PE embedded in the binary. Both widths are
# committed, so a build without mingw works; this target rebuilds them from
# internal/ntobjects/probe/ntobjprobe.c when the source changes.
probe:
	x86_64-w64-mingw32-gcc -Os -s -o internal/ntobjects/probe/ntobjprobe64.exe \
		internal/ntobjects/probe/ntobjprobe.c -lntdll
	i686-w64-mingw32-gcc -Os -s -o internal/ntobjects/probe/ntobjprobe32.exe \
		internal/ntobjects/probe/ntobjprobe.c -lntdll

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
