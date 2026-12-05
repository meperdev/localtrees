// Package mcp owns the Model Context Protocol surface: the tool contract, the
// transport and the error envelope. It is transport only — it never talks to
// the daemon, so the protocol stays testable without a running daemon.
//
// The official go-sdk (github.com/modelcontextprotocol/go-sdk) is imported
// here and nowhere else: the daemon and the CLI stay on the standard library,
// and an SDK upgrade can only change the contract in this package.
package mcp

import (
	"context"
	_ "embed"
	"encoding/json"
	"io"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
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

// supportedProtocolVersions is pinned explicitly so an SDK upgrade cannot
// change the negotiated era without a failing test.
var supportedProtocolVersions = []string{
	"2026-07-28",
	"2025-11-25",
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

// SupportedProtocolVersions returns the pinned versions the server accepts.
func SupportedProtocolVersions() []string {
	return append([]string(nil), supportedProtocolVersions...)
}

// NewServer builds the SDK server with the embedded instructions, the pinned
// protocol versions and every tool from the single contract table.
func NewServer(version string, h Handler) *sdkmcp.Server {
	srv := sdkmcp.NewServer(
		&sdkmcp.Implementation{Name: "localtrees", Title: "LocalTrees", Version: version},
		&sdkmcp.ServerOptions{
			Instructions:              Instructions,
			SupportedProtocolVersions: supportedProtocolVersions,
		},
	)
	srv.AddReceivingMiddleware(codedToolErrors)
	for _, def := range toolDefs() {
		d := def
		sdkmcp.AddTool[map[string]any, any](srv, d.sdkTool(), func(ctx context.Context, _ *sdkmcp.CallToolRequest, args map[string]any) (*sdkmcp.CallToolResult, any, error) {
			return toCallResult(h(ctx, d.Name, args)), nil, nil
		})
	}
	return srv
}

// codedToolErrors keeps schema-validation failures inside our coded envelope.
// The SDK validates input before the handler and reports a prose isError; an
// agent that follows instructions.md expects error.code, so we wrap that prose
// as invalid_arguments. Results that already carry an envelope pass through.
func codedToolErrors(next sdkmcp.MethodHandler) sdkmcp.MethodHandler {
	return func(ctx context.Context, method string, req sdkmcp.Request) (sdkmcp.Result, error) {
		res, err := next(ctx, method, req)
		if err != nil || method != "tools/call" {
			return res, err
		}
		call, ok := res.(*sdkmcp.CallToolResult)
		if !ok || !call.IsError {
			return res, err
		}
		text, ok := singleText(call)
		if !ok || isCodedEnvelope(text) {
			return res, err
		}
		return toCallResult(ErrorResult(CodeInvalidArguments, text, &Next{Tool: "localtrees_guide"}, nil)), nil
	}
}

func singleText(res *sdkmcp.CallToolResult) (string, bool) {
	if len(res.Content) != 1 {
		return "", false
	}
	text, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		return "", false
	}
	return text.Text, true
}

func isCodedEnvelope(text string) bool {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &env); err != nil {
		return false
	}
	return env.Error.Code != ""
}

// Serve runs the server over the given streams. Production passes os.Stdin and
// os.Stdout; nothing else may write to stdout.
func Serve(ctx context.Context, version string, h Handler, in io.Reader, out io.Writer) error {
	transport := &sdkmcp.IOTransport{Reader: io.NopCloser(in), Writer: nopWriteCloser{out}}
	return NewServer(version, h).Run(ctx, transport)
}

func toCallResult(r Result) *sdkmcp.CallToolResult {
	res := &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: r.Text}},
		IsError: r.IsError,
	}
	if r.Untrusted {
		res.SetMeta(map[string]any{
			"provenance": map[string]any{"untrusted_content": true},
		})
	}
	return res
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
