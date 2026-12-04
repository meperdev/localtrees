package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestServeHandshakeToolsAndErrors(t *testing.T) {
	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"x":"y"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"boom","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"nope"}`,
	}, "\n"))

	var out bytes.Buffer
	srv := &Server{
		In:      in,
		Out:     &out,
		Version: "test",
		Tools: []Tool{
			{Name: "echo", Description: "echoes"},
			{Name: "boom", Description: "fails"},
		},
		Call: func(name string, args json.RawMessage) (string, error) {
			if name == "boom" {
				return "", errors.New("falló")
			}
			return "ok:" + string(args), nil
		},
	}

	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	var got []map[string]any
	dec := json.NewDecoder(&out)
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		got = append(got, m)
	}

	// Six requests, one of them a notification: five responses.
	if len(got) != 5 {
		t.Fatalf("got %d responses, want 5: %+v", len(got), got)
	}

	init, _ := got[0]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v, want 2025-06-18", init["protocolVersion"])
	}
	info, _ := init["serverInfo"].(map[string]any)
	if info["name"] != "localtrees" {
		t.Errorf("serverInfo.name = %v, want localtrees", info["name"])
	}
	if info["title"] != "LocalTrees" {
		t.Errorf("serverInfo.title = %v, want LocalTrees", info["title"])
	}

	list, _ := got[1]["result"].(map[string]any)
	tools, _ := list["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(tools))
	}

	call, _ := got[2]["result"].(map[string]any)
	if call["isError"] != false {
		t.Errorf("successful call flagged isError: %+v", call)
	}
	content, _ := call["content"].([]any)
	first, _ := content[0].(map[string]any)
	if first["text"] != `ok:{"x":"y"}` {
		t.Errorf("text = %v, want ok:{\"x\":\"y\"}", first["text"])
	}

	failed, _ := got[3]["result"].(map[string]any)
	if failed["isError"] != true {
		t.Errorf("failed call not flagged isError: %+v", failed)
	}
	fcontent, _ := failed["content"].([]any)
	ffirst, _ := fcontent[0].(map[string]any)
	if ffirst["text"] != "falló" {
		t.Errorf("error text = %v, want falló", ffirst["text"])
	}

	rpcErr, _ := got[4]["error"].(map[string]any)
	if rpcErr["code"].(float64) != -32601 {
		t.Errorf("unknown method code = %v, want -32601", rpcErr["code"])
	}
}

func TestUnknownToolIsAToolErrorNotACrash(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
	var out bytes.Buffer
	srv := &Server{In: in, Out: &out, Tools: []Tool{{Name: "known"}}}

	if err := srv.Serve(); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode: %v", err)
	}
	result, _ := res["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("unknown tool did not surface as isError: %+v", res)
	}
}

func TestPing(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"ping"}`)
	var out bytes.Buffer
	if err := (&Server{In: in, Out: &out}).Serve(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":9`) {
		t.Fatalf("ping response lost the id: %s", out.String())
	}
}

func TestInitializeCarriesInstructions(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`)
	var out bytes.Buffer
	if err := (&Server{In: in, Out: &out}).Serve(); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("decode: %v", err)
	}
	result, _ := res["result"].(map[string]any)
	text, _ := result["instructions"].(string)
	if len(text) < 200 {
		t.Fatalf("instructions missing or too short: %q", text)
	}
	for _, want := range []string{"localtrees_url", "localtrees_logs", "NUNCA"} {
		if !strings.Contains(text, want) {
			t.Errorf("instructions do not mention %q", want)
		}
	}
}
