// Package mcp implements the Model Context Protocol over stdio, which is the
// one transport every client supports (opencode, Claude Code, Codex, Pi).
//
// The server is transport only: it parses JSON-RPC, lists tools and forwards
// calls to the injected Call function. It never talks to the daemon directly,
// so the protocol stays testable without a running daemon.
package mcp

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Instructions is the compact agent contract. It travels in the initialize
// result so a client that knows nothing about localtrees starts with the rules
// instead of inferring them from tool names.
//
//go:embed instructions.md
var Instructions string

// Guide is the long form, served on demand by the localtrees_guide tool.
//
//go:embed guide.md
var Guide string

const (
	defaultProtocol = "2025-06-18"
	serverName      = "localtrees"
	serverTitle     = "LocalTrees"
)

// Tool is one advertised tool.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Server speaks MCP over In/Out.
type Server struct {
	In      io.Reader
	Out     io.Writer
	Version string
	Tools   []Tool
	// Call returns the text content of a tool result.
	Call func(name string, args json.RawMessage) (string, error)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve reads messages until EOF.
func (s *Server) Serve() error {
	dec := json.NewDecoder(s.In)
	enc := json.NewEncoder(s.Out)

	for {
		var req request
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}

		resp, ok := s.handle(req)
		if !ok {
			continue // notification: no response, by protocol
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
}

func (s *Server) handle(req request) (response, bool) {
	isNotification := len(req.ID) == 0
	resp := response{JSONRPC: "2.0", ID: req.ID}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := p.ProtocolVersion
		if version == "" {
			version = defaultProtocol
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": serverName, "title": serverTitle, "version": s.Version},
			"instructions":    Instructions,
		}

	case "notifications/initialized", "initialized":
		return response{}, false

	case "ping":
		resp.Result = map[string]any{}

	case "tools/list":
		tools := s.Tools
		if tools == nil {
			tools = []Tool{}
		}
		resp.Result = map[string]any{"tools": tools}

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{Code: -32602, Message: "params inválidos: " + err.Error()}
			break
		}
		if p.Arguments == nil {
			p.Arguments = json.RawMessage("{}")
		}
		text, err := s.call(p.Name, p.Arguments)
		if err != nil {
			resp.Result = toolResult(err.Error(), true)
			break
		}
		resp.Result = toolResult(text, false)

	default:
		resp.Error = &rpcError{Code: -32601, Message: "método desconocido: " + req.Method}
	}

	return resp, !isNotification
}

func (s *Server) call(name string, args json.RawMessage) (string, error) {
	for _, t := range s.Tools {
		if t.Name == name {
			if s.Call == nil {
				return "", fmt.Errorf("sin handler para %q", name)
			}
			return s.Call(name, args)
		}
	}
	return "", fmt.Errorf("tool desconocida: %q", name)
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
}
