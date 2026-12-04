BIN := bin/localtrees

.PHONY: build test fmt vet cap check clean

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BIN) ./cmd/localtrees

test:
	go test -race ./...

fmt:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needs to run on:"; echo "$$out"; exit 1; fi

vet:
	go vet ./...

# Port 80 needs CAP_NET_BIND_SERVICE, and every rebuild drops it. Use this,
# not `make build`, when you want the binary to bind :80.
cap: build
	sudo setcap cap_net_bind_service=+ep $(BIN)

check: fmt vet test

clean:
	rm -rf bin

# Deliberately no `install` target while the handoff is open (orphans, health
# wait, systemd). This binary is separate from the legacy bash CLI in
# ~/.local/bin/devstack, so installing it by hand no longer collides with the
# Omarchy plugin.
