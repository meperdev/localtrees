BIN := bin/localtrees

.PHONY: build test vet cap check clean

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BIN) ./cmd/localtrees

test:
	go test -race ./...

vet:
	go vet ./...

# Port 80 needs CAP_NET_BIND_SERVICE, and every rebuild drops it. Use this,
# not `make build`, when you want the binary to bind :80.
cap: build
	sudo setcap cap_net_bind_service=+ep $(BIN)

check: vet test

clean:
	rm -rf bin

# Deliberately no `install` target while the handoff is open (orphans, health
# wait, systemd). This binary is separate from the legacy bash CLI in
# ~/.local/bin/devstack, so installing it by hand no longer collides with the
# Omarchy plugin.
