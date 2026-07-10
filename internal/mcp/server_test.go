package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type fakeBackend struct {
	method string
	path   string
	body   map[string]any
}

func (b *fakeBackend) Do(_ context.Context, method, path string, body any) (json.RawMessage, error) {
	b.method, b.path = method, path
	if body != nil {
		b.body, _ = body.(map[string]any)
	}
	return json.RawMessage(`{"id":"run_123","status":"queued"}`), nil
}

func TestInitializeListAndProposeShip(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"propose_ship","arguments":{"projectId":"portal","environment":"production"}}}`,
	}, "\n") + "\n"
	backend := &fakeBackend{}
	var output bytes.Buffer
	server := Server{Backend: backend, Input: strings.NewReader(input), Output: &output, Version: "test"}
	if err := server.Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("responses = %d\n%s", len(lines), output.String())
	}
	if !strings.Contains(lines[0], ProtocolVersion) || !strings.Contains(lines[1], "propose_ship") {
		t.Fatalf("unexpected responses: %s", output.String())
	}
	if strings.Contains(lines[1], "cancel_run") {
		t.Fatalf("MCP exposed local cancellation authority: %s", lines[1])
	}
	if backend.method != "POST" || backend.path != "/v1/runs" || backend.body["forceApproval"] != true {
		t.Fatalf("backend call method=%s path=%s body=%v", backend.method, backend.path, backend.body)
	}
	if !strings.Contains(lines[2], "run_123") {
		t.Fatalf("tool result missing run: %s", lines[2])
	}
}

func TestCancelRunIsNotAnMCPTool(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cancel_run","arguments":{"runId":"run_123"}}}` + "\n"
	backend := &fakeBackend{}
	var output bytes.Buffer
	if err := (Server{Backend: backend, Input: strings.NewReader(input), Output: &output}).Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "unknown tool cancel_run") || backend.path != "" {
		t.Fatalf("unexpected cancellation response/backend call: %s, path=%q", output.String(), backend.path)
	}
}

func TestMissingToolArgumentReturnsToolError(t *testing.T) {
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_run","arguments":{}}}` + "\n"
	var output bytes.Buffer
	if err := (Server{Backend: &fakeBackend{}, Input: strings.NewReader(input), Output: &output}).Serve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"isError":true`) || !strings.Contains(output.String(), "runId is required") {
		t.Fatalf("unexpected response: %s", output.String())
	}
}
