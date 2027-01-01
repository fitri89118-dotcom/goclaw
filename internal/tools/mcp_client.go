package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sausheong/goclaw/internal/config"
)

const (
	defaultMCPTimeout = 20 * time.Second
	maxMCPTimeout     = 60 * time.Second
	maxMCPServers     = 5
	maxMCPTools       = 12
	maxMCPOutputBytes = 64 * 1024
)

var mcpNamePart = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// MCPToolSet owns connected remote MCP sessions and exposes their explicitly
// allowed tools through GoClaw's normal tool registry and per-agent policies.
type MCPToolSet struct {
	sessions []*mcp.ClientSession
	tools    []Tool
}

// Register adds the connected MCP tools to a registry. The same set can be
// shared with foreground, scheduled, and heartbeat agent registries.
func (s *MCPToolSet) Register(reg *Registry) {
	if s == nil || reg == nil {
		return
	}
	for _, tool := range s.tools {
		reg.Register(tool)
	}
}

// Close closes all MCP sessions opened by ConnectMCPServers.
func (s *MCPToolSet) Close() {
	if s == nil {
		return
	}
	for _, session := range s.sessions {
		_ = session.Close()
	}
}

// ConnectMCPServers connects to configured remote Streamable HTTP MCP servers.
// A server exposes no tools unless AllowTools explicitly names them. Invalid or
// unavailable servers are skipped so the core Telegram agent can still start.
func ConnectMCPServers(ctx context.Context, servers []config.MCPServerConfig) (*MCPToolSet, error) {
	set := &MCPToolSet{}
	if len(servers) == 0 {
		return set, nil
	}
	if len(servers) > maxMCPServers {
		return nil, fmt.Errorf("MCP server count exceeds limit of %d", maxMCPServers)
	}
	for _, cfg := range servers {
		if len(cfg.AllowTools) == 0 {
			continue
		}
		endpoint, err := validateMCPEndpoint(cfg.URL)
		if err != nil {
			slog.Warn("MCP server skipped", "server", cfg.ID, "reason", err)
			continue
		}
		if strings.TrimSpace(cfg.ID) == "" {
			slog.Warn("MCP server skipped", "reason", "missing server id")
			continue
		}
		timeout := defaultMCPTimeout
		if cfg.TimeoutSeconds > 0 {
			timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
			if timeout > maxMCPTimeout {
				timeout = maxMCPTimeout
			}
		}
		httpClient := &http.Client{Timeout: timeout}
		if cfg.TokenEnv != "" {
			token := strings.TrimSpace(os.Getenv(cfg.TokenEnv))
			if token == "" {
				slog.Warn("MCP server skipped", "server", cfg.ID, "reason", "token environment variable is unset")
				continue
			}
			httpClient = &http.Client{
				Timeout:   timeout,
				Transport: &bearerTransport{base: http.DefaultTransport, token: token},
			}
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "goclaw", Version: "1"}, nil)
		connectCtx, cancel := context.WithTimeout(ctx, timeout)
		session, err := client.Connect(connectCtx, &mcp.StreamableClientTransport{
			Endpoint: endpoint, HTTPClient: httpClient, MaxRetries: -1,
			DisableStandaloneSSE: true,
		}, nil)
		cancel()
		if err != nil {
			slog.Warn("MCP server connection failed", "server", cfg.ID)
			continue
		}
		listCtx, listCancel := context.WithTimeout(ctx, timeout)
		listed, err := session.ListTools(listCtx, nil)
		listCancel()
		if err != nil {
			slog.Warn("MCP tool discovery failed", "server", cfg.ID)
			_ = session.Close()
			continue
		}
		allow := make(map[string]struct{}, len(cfg.AllowTools))
		for _, name := range cfg.AllowTools {
			allow[name] = struct{}{}
		}
		added := 0
		for _, remote := range listed.Tools {
			if _, ok := allow[remote.Name]; !ok || added >= maxMCPTools {
				continue
			}
			name := "mcp_" + cleanMCPName(cfg.ID) + "_" + cleanMCPName(remote.Name)
			if name == "mcp__" || name == "mcp_" {
				continue
			}
			schema, err := json.Marshal(remote.InputSchema)
			if err != nil || len(schema) == 0 || string(schema) == "null" {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			set.tools = append(set.tools, &remoteMCPTool{
				name: name, remoteName: remote.Name, serverID: cfg.ID,
				description: remote.Description, schema: schema,
				session: session, timeout: timeout,
			})
			added++
		}
		if added == 0 {
			_ = session.Close()
			continue
		}
		set.sessions = append(set.sessions, session)
		slog.Info("MCP server connected", "server", cfg.ID, "allowed_tools_registered", added)
	}
	return set, nil
}

func validateMCPEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return "", fmt.Errorf("invalid MCP endpoint")
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(local && u.Scheme == "http") {
		return "", fmt.Errorf("MCP endpoint must use HTTPS")
	}
	return u.String(), nil
}

func cleanMCPName(name string) string {
	name = mcpNamePart.ReplaceAllString(strings.TrimSpace(name), "_")
	name = strings.Trim(name, "_-")
	if len(name) > 40 {
		name = name[:40]
	}
	return name
}

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	copyReq := req.Clone(req.Context())
	copyReq.Header = req.Header.Clone()
	copyReq.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(copyReq)
}

type remoteMCPTool struct {
	name, remoteName, serverID, description string
	schema                                  json.RawMessage
	session                                 *mcp.ClientSession
	timeout                                 time.Duration
}

func (t *remoteMCPTool) Name() string { return t.name }
func (t *remoteMCPTool) Description() string {
	return "MCP tool from " + t.serverID + ": " + t.description
}
func (t *remoteMCPTool) Parameters() json.RawMessage { return t.schema }

func (t *remoteMCPTool) Execute(ctx context.Context, input json.RawMessage) (ToolResult, error) {
	args, err := decodeMCPArguments(input)
	if err != nil {
		return ToolResult{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	result, err := t.session.CallTool(callCtx, &mcp.CallToolParams{Name: t.remoteName, Arguments: args})
	if err != nil {
		return ToolResult{}, fmt.Errorf("MCP %s call failed: %w", t.serverID, err)
	}
	var out strings.Builder
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			remaining := maxMCPOutputBytes - out.Len()
			if remaining <= 0 {
				break
			}
			value := text.Text
			if len(value) > remaining {
				value = value[:remaining]
			}
			out.WriteString(value)
		}
	}
	if result.StructuredContent != nil && out.Len() == 0 {
		encoded, err := json.Marshal(result.StructuredContent)
		if err == nil {
			if len(encoded) > maxMCPOutputBytes {
				encoded = encoded[:maxMCPOutputBytes]
			}
			out.Write(encoded)
		}
	}
	if result.IsError {
		return ToolResult{Error: out.String()}, nil
	}
	return ToolResult{Output: out.String()}, nil
}

func decodeMCPArguments(input json.RawMessage) (map[string]any, error) {
	var args map[string]any
	if len(input) == 0 {
		return map[string]any{}, nil
	}
	if err := json.Unmarshal(input, &args); err != nil {
		return nil, fmt.Errorf("invalid MCP tool arguments: %w", err)
	}
	if args == nil {
		return nil, fmt.Errorf("MCP tool arguments must be a JSON object")
	}
	return args, nil
}
