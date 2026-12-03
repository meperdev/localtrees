BIN := bin/devstack

.PHONY: build test vet cap check clean

build:
	CGO_ENABLED=0 go build -ldflags="-s -w" -o $(BIN) ./cmd/devstack

test:
	go test ./...

vet:
	go vet ./...

# Port 80 needs CAP_NET_BIND_SERVICE, and every rebuild drops it. Use this,
# not `make build`, when you want the binary to bind :80.
cap: build
	sudo setcap cap_net_bind_service=+ep $(BIN)

check: vet test

clean:
	rm -rf bin

# Deliberately no `install` target: ~/.local/bin/devstack is still the bash
# CLI that runs the real projects. Overwriting it before docker services and
# declared tasks exist would break MeperPOS. Install by hand when the gap is
# closed.
