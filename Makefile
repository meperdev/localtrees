BIN := bin/localtrees
PREFIX ?= $(HOME)/.local

.PHONY: build test fmt vet cap check clean install uninstall

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BIN) ./cmd/localtrees

test:
	go test -race ./...

fmt:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needs to run on:"; echo "$$out"; exit 1; fi

vet:
	go vet ./...

# Port 80 needs CAP_NET_BIND_SERVICE, and every rebuild drops it. Use this,
# not `make build`, when you want the binary to bind :80. Optional: the default
# port 7080 needs no capability.
cap: build
	sudo setcap cap_net_bind_service=+ep $(BIN)

install: build
	install -d $(PREFIX)/bin
	install -m 0755 $(BIN) $(PREFIX)/bin/localtrees

uninstall:
	rm -f $(PREFIX)/bin/localtrees

check: fmt vet test

clean:
	rm -rf bin

# Optional: make cap is Linux-only for port 80; localtrees config set port 80 explains the sysctl alternative.
