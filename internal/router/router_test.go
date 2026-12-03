package router

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mustTable(t *testing.T, routes []Route) *Table {
	t.Helper()
	table, err := NewTable(routes)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	return table
}

func TestProxyRoutesByHost(t *testing.T) {
	backend := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Backend", name)
			w.Header().Set("X-Saw-Host", r.Header.Get("X-Forwarded-Host"))
			w.Header().Set("X-Devstack-Host", r.Header.Get("X-Devstack-Host"))
			w.Header().Set("X-Saw-Path", r.URL.Path)
			fmt.Fprintf(w, "backend=%s", name)
		}))
	}
	a, b := backend("a"), backend("b")
	defer a.Close()
	defer b.Close()

	table := mustTable(t, []Route{
		{Host: "a.demo.localhost", Target: a.URL},
		{Host: "b.demo.localhost", Target: b.URL},
	})
	proxy := httptest.NewServer(table.Handler())
	defer proxy.Close()

	req, err := http.NewRequest(http.MethodGet, proxy.URL+"/deep/path?x=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "b.demo.localhost:7080"

	res, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(res.Body)
	if got := string(body); got != "backend=b" {
		t.Fatalf("body = %q, want backend=b", got)
	}
	if got := res.Header.Get("X-Saw-Path"); got != "/deep/path" {
		t.Errorf("path = %q, want /deep/path", got)
	}
	if got := res.Header.Get("X-Saw-Host"); !strings.HasPrefix(got, "b.demo.localhost") {
		t.Errorf("X-Forwarded-Host = %q, want it to start with b.demo.localhost", got)
	}
	if got := res.Header.Get("X-Devstack-Host"); got != "b.demo.localhost" {
		t.Errorf("X-Devstack-Host = %q, want b.demo.localhost", got)
	}
}

func TestUnknownHostIs404AndListsRoutes(t *testing.T) {
	table := mustTable(t, []Route{{Host: "known.demo.localhost", Target: "http://127.0.0.1:1"}})
	proxy := httptest.NewServer(table.Handler())
	defer proxy.Close()

	req, _ := http.NewRequest(http.MethodGet, proxy.URL, nil)
	req.Host = "typo.demo.localhost"

	res, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "known.demo.localhost") {
		t.Errorf("404 body does not list the known host: %s", body)
	}
}

func TestDeadBackendIs502(t *testing.T) {
	// Reserve a port, then close it: nothing listens there any more.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	table := mustTable(t, []Route{{Host: "dead.demo.localhost", Target: "http://" + addr}})
	proxy := httptest.NewServer(table.Handler())
	defer proxy.Close()

	req, _ := http.NewRequest(http.MethodGet, proxy.URL, nil)
	req.Host = "dead.demo.localhost"

	res, err := proxy.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", res.StatusCode)
	}
}

// TestWebSocketUpgradePassesThrough is the load-bearing test of the project:
// HMR (Vite, Next) is a WebSocket, and a proxy that buffers or drops the 101
// makes every dev server look broken.
func TestWebSocketUpgradePassesThrough(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()

		fmt.Fprint(brw, "HTTP/1.1 101 Switching Protocols\r\n")
		fmt.Fprint(brw, "Upgrade: websocket\r\n")
		fmt.Fprint(brw, "Connection: Upgrade\r\n")
		fmt.Fprint(brw, "X-Backend: ws\r\n\r\n")
		if err := brw.Flush(); err != nil {
			return
		}

		line, err := brw.ReadString('\n')
		if err != nil {
			return
		}
		fmt.Fprint(brw, "pong:"+line)
		brw.Flush()
	}))
	defer backend.Close()

	table := mustTable(t, []Route{{Host: "ws.demo.localhost", Target: backend.URL}})
	proxy := httptest.NewServer(table.Handler())
	defer proxy.Close()

	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(proxy.URL, "http://"), 2*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))

	fmt.Fprint(conn, "GET /hmr HTTP/1.1\r\n")
	fmt.Fprint(conn, "Host: ws.demo.localhost\r\n")
	fmt.Fprint(conn, "Upgrade: websocket\r\n")
	fmt.Fprint(conn, "Connection: Upgrade\r\n")
	fmt.Fprint(conn, "Sec-WebSocket-Version: 13\r\n")
	fmt.Fprint(conn, "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")

	br := bufio.NewReader(conn)

	status, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !strings.Contains(status, "101") {
		t.Fatalf("status line = %q, want 101 Switching Protocols", status)
	}

	var headers []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read headers: %v", err)
		}
		if line == "\r\n" {
			break
		}
		headers = append(headers, line)
	}
	if !strings.Contains(strings.Join(headers, ""), "X-Backend: ws") {
		t.Fatalf("backend handshake headers lost: %q", headers)
	}

	if _, err := conn.Write([]byte("ping\n")); err != nil {
		t.Fatalf("write frame: %v", err)
	}
	reply, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if reply != "pong:ping\n" {
		t.Fatalf("reply = %q, want %q", reply, "pong:ping\n")
	}
}

func TestDuplicateHostRejected(t *testing.T) {
	_, err := NewTable([]Route{
		{Host: "dup.demo.localhost", Target: "http://127.0.0.1:1"},
		{Host: "DUP.demo.localhost:7080", Target: "http://127.0.0.1:2"},
	})
	if err == nil {
		t.Fatal("expected an error for the duplicated host")
	}
}
