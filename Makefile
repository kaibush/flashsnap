BINARY := flashsnap
DIST := dist
LDFLAGS := -s -w

.PHONY: all build linux-amd64 linux-arm64 windows-amd64 darwin-arm64 test clean

all: linux-amd64 linux-arm64 windows-amd64 darwin-arm64

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY) ./cmd/flashsnap

# Static x86_64 binary with ZERO glibc dependency (runs cleanly on glibc 2.28 / EL8 / gd-linux!)
linux-amd64:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-amd64 ./cmd/flashsnap

linux-arm64:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-arm64 ./cmd/flashsnap

windows-amd64:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-windows-amd64.exe ./cmd/flashsnap

darwin-arm64:
	@mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-darwin-arm64 ./cmd/flashsnap

test:
	CGO_ENABLED=0 go test -v ./...

clean:
	rm -rf $(DIST)
