package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sausheong/goclaw/internal/config"
)

func TestValidateMCPEndpoint(t *testing.T) {
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://tools.example/mcp", true},
		{"http://localhost:8080/mcp", true},
		{"http://tools.example/mcp", false},
		{"https://user:pass@tools.example/mcp", false},
		{"https://tools.example/mcp?token=secret", false},
		{"file:///tmp/mcp", false},
	} {
		_, err := validateMCPEndpoint(tc.url)
		if (err == nil) != tc.ok {
			t.Errorf("validateMCPEndpoint(%q) error = %v, want ok=%v", tc.url, err, tc.ok)
		}
	}
}

func TestDecodeMCPArgumentsRejectsNonObjects(t *testing.T) {
	for _, input := range []string{"not json", `[]`, `null`} {
		if _, err := decodeMCPArguments(json.RawMessage(input)); err == nil {
			t.Errorf("decodeMCPArguments(%q) unexpectedly succeeded", input)
		}
	}
	args, err := decodeMCPArguments(json.RawMessage(`{"q":"ok"}`))
	if err != nil || args["q"] != "ok" {
		t.Fatalf("decodeMCPArguments returned %#v, %v", args, err)
	}
}

func TestConnectMCPServersUsesExplicitAllowlistAndCallsTool(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "greet", Description: "greet a person"},
		func(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "hello " + in.Name}}}, nil, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{})
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()

	set, err := ConnectMCPServers(context.Background(), []config.MCPServerConfig{{
		ID: "demo", URL: httpServer.URL + "/mcp", AllowTools: []string{"greet"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	reg := NewRegistry()
	set.Register(reg)
	if got := reg.Names(); len(got) != 1 || got[0] != "mcp_demo_greet" {
		t.Fatalf("registered names = %v, want [mcp_demo_greet]", got)
	}
	result, err := reg.Execute(context.Background(), "mcp_demo_greet", []byte(`{"name":"Buddy"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "hello Buddy" {
		t.Fatalf("output = %q, want %q", result.Output, "hello Buddy")
	}
}

func TestConnectMCPServersDoesNotExposeUnlistedTools(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "allowed"}, func(context.Context, *mcp.CallToolRequest, any) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: "secret"}, func(context.Context, *mcp.CallToolRequest, any) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{}))
	defer httpServer.Close()

	set, err := ConnectMCPServers(context.Background(), []config.MCPServerConfig{{
		ID: "safe", URL: httpServer.URL, AllowTools: []string{"allowed"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	reg := NewRegistry()
	set.Register(reg)
	if got := reg.Names(); len(got) != 1 || got[0] != "mcp_safe_allowed" {
		t.Fatalf("registered names = %v, want only allowed MCP tool", got)
	}
}

func TestConnectMCPServersBearerTokenFromEnvironment(t *testing.T) {
	t.Setenv("TEST_MCP_TOKEN", "secret-value")
	var gotAuth string
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "status"}, func(context.Context, *mcp.CallToolRequest, any) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		handler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()

	set, err := ConnectMCPServers(context.Background(), []config.MCPServerConfig{{
		ID: "auth", URL: httpServer.URL, TokenEnv: "TEST_MCP_TOKEN", AllowTools: []string{"status"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if gotAuth != "Bearer secret-value" {
		t.Fatalf("Authorization = %q, want bearer token", gotAuth)
	}
	if got := os.Getenv("TEST_MCP_TOKEN"); got != "secret-value" {
		t.Fatalf("test environment token changed: %q", got)
	}
}
