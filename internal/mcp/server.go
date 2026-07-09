package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const ProtocolVersion = "2025-11-25"

type Backend interface {
	Do(context.Context, string, string, any) (json.RawMessage, error)
}

type HTTPBackend struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

func (b HTTPBackend) Do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(b.BaseURL, "/")+path, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if b.Token != "" {
		request.Header.Set("Authorization", "Bearer "+b.Token)
	}
	client := b.Client
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var problem map[string]string
		if json.Unmarshal(data, &problem) == nil && problem["error"] != "" {
			return nil, errors.New(problem["error"])
		}
		return nil, fmt.Errorf("ReleasePlane API returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	return data, nil
}

type Server struct {
	Backend Backend
	Input   io.Reader
	Output  io.Writer
	Version string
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
	Data    any    `json:"data,omitempty"`
}

func (s Server) Serve(ctx context.Context) error {
	if s.Backend == nil {
		return errors.New("MCP backend is required")
	}
	input := s.Input
	if input == nil {
		return errors.New("MCP input is required")
	}
	output := s.Output
	if output == nil {
		return errors.New("MCP output is required")
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	encoder := json.NewEncoder(output)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var request request
		if err := json.Unmarshal(line, &request); err != nil {
			if err := encoder.Encode(response{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}}); err != nil {
				return err
			}
			continue
		}
		result, rpcErr := s.handle(ctx, request)
		if len(request.ID) == 0 {
			continue
		}
		if err := encoder.Encode(response{JSONRPC: "2.0", ID: request.ID, Result: result, Error: rpcErr}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s Server) handle(ctx context.Context, request request) (any, *rpcError) {
	switch request.Method {
	case "initialize":
		version := s.Version
		if version == "" {
			version = "0.1.0-dev"
		}
		return map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]string{"name": "releaseplane", "version": version},
			"instructions":    "ReleasePlane agents may inspect and request workflows. Ship requests always require local approval before deployment.",
		}, nil
	case "notifications/initialized":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": tools()}, nil
	case "tools/call":
		return s.callTool(ctx, request.Params)
	default:
		return nil, &rpcError{Code: -32601, Message: "method not found"}
	}
}

func (s Server) callTool(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var call struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid tool arguments", Data: err.Error()}
	}
	method, path := http.MethodGet, ""
	var body any
	switch call.Name {
	case "list_projects":
		path = "/v1/projects"
	case "list_runs":
		path = "/v1/runs"
	case "get_run":
		runID, err := requiredString(call.Arguments, "runId")
		if err != nil {
			return toolError(err), nil
		}
		path = "/v1/runs/" + runID
	case "start_review", "start_validation", "propose_ship":
		projectID, err := requiredString(call.Arguments, "projectId")
		if err != nil {
			return toolError(err), nil
		}
		intent := map[string]string{"start_review": "review", "start_validation": "validate", "propose_ship": "ship"}[call.Name]
		body = map[string]any{
			"projectId":     projectID,
			"intent":        intent,
			"branch":        optionalString(call.Arguments, "branch"),
			"environment":   optionalString(call.Arguments, "environment"),
			"requestedBy":   "mcp-agent",
			"forceApproval": call.Name == "propose_ship",
		}
		method, path = http.MethodPost, "/v1/runs"
	case "cancel_run":
		runID, err := requiredString(call.Arguments, "runId")
		if err != nil {
			return toolError(err), nil
		}
		method, path = http.MethodPost, "/v1/runs/"+runID+"/cancel"
		body = map[string]any{}
	default:
		return nil, &rpcError{Code: -32602, Message: "unknown tool " + call.Name}
	}
	result, err := s.Backend.Do(ctx, method, path, body)
	if err != nil {
		return toolError(err), nil
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, result, "", "  ") != nil {
		pretty.Write(result)
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": pretty.String()}}, "isError": false}, nil
}

func toolError(err error) map[string]any {
	return map[string]any{"content": []map[string]string{{"type": "text", "text": err.Error()}}, "isError": true}
}

func requiredString(arguments map[string]any, name string) (string, error) {
	value := optionalString(arguments, name)
	if value == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	if strings.ContainsAny(value, "/\\") {
		return "", fmt.Errorf("%s contains invalid path characters", name)
	}
	return value, nil
}

func optionalString(arguments map[string]any, name string) string {
	value, _ := arguments[name].(string)
	return strings.TrimSpace(value)
}

func tools() []map[string]any {
	projectInput := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"projectId":   map[string]string{"type": "string", "description": "Registered ReleasePlane project ID"},
			"branch":      map[string]string{"type": "string", "description": "Optional branch or revision; current branch is used when omitted"},
			"environment": map[string]string{"type": "string", "description": "Deployment environment; production is used when configured and omitted"},
		},
		"required":             []string{"projectId"},
		"additionalProperties": false,
	}
	runInput := map[string]any{
		"type": "object", "properties": map[string]any{"runId": map[string]string{"type": "string"}},
		"required": []string{"runId"}, "additionalProperties": false,
	}
	return []map[string]any{
		{"name": "list_projects", "title": "List ReleasePlane projects", "description": "List registered projects and manifest approval state.", "inputSchema": map[string]any{"type": "object", "additionalProperties": false}},
		{"name": "list_runs", "title": "List release runs", "description": "List recent multi-project release runs and current status.", "inputSchema": map[string]any{"type": "object", "additionalProperties": false}},
		{"name": "get_run", "title": "Get release run", "description": "Read one run and its deterministic step evidence.", "inputSchema": runInput},
		{"name": "start_review", "title": "Start agent review", "description": "Start a bounded review and repair workflow without testing or deployment.", "inputSchema": projectInput},
		{"name": "start_validation", "title": "Start validation", "description": "Review, repair, and run required checks on an isolated merge candidate.", "inputSchema": projectInput},
		{"name": "propose_ship", "title": "Propose shipping", "description": "Start the complete governed release workflow. Agent-originated requests always require local deployment approval.", "inputSchema": projectInput},
		{"name": "cancel_run", "title": "Cancel release run", "description": "Request cancellation of a queued or active run.", "inputSchema": runInput},
	}
}
