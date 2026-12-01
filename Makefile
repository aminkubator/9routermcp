VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test dist clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o 9routermcp .

test:
	go vet ./...
	go test -race -count=1 ./...

# One binary per platform where 9router runs.
PLATFORMS := linux/amd64 linux/arm64 darwin/arm64 windows/amd64
dist:
	rm -rf dist && mkdir -p dist
	$(foreach p,$(PLATFORMS),GOOS=$(word 1,$(subst /, ,$(p))) GOARCH=$(word 2,$(subst /, ,$(p))) CGO_ENABLED=0 \
	  go build -trimpath -ldflags "$(LDFLAGS)" -o dist/9routermcp-$(subst /,-,$(p))$(if $(findstring windows,$(p)),.exe) . &&) true
	ls -l dist

clean:
	rm -rf 9routermcp dist
