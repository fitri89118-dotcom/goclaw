package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/sausheong/goclaw/internal/config"
	"github.com/sausheong/goclaw/internal/memory"
	"github.com/sausheong/goclaw/internal/tools"
)

// mcpCmd exposes GoClaw's durable memory tool through the official MCP Go SDK.
// The SDK owns protocol negotiation, JSON-RPC framing, validation boundaries,
// and stdio transport handling.
func mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run GoClaw's MCP memory server over stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			manager := memory.NewManager(filepath.Join(config.DefaultDataDir(), "memory"))
			if err := manager.Load(); err != nil {
				return fmt.Errorf("load memory: %w", err)
			}
			memoryTool := &tools.MemoryTool{Manager: manager}

			server := mcp.NewServer(&mcp.Implementation{
				Name:    "goclaw-memory",
				Version: version,
			}, nil)
			server.AddTool(&mcp.Tool{
				Name:        "memory",
				Description: "Search, save, list, or delete durable GoClaw memories. Include source, confidence, and status when saving evidence.",
				InputSchema: json.RawMessage(memoryTool.Parameters()),
			}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if req.Params == nil {
					return nil, fmt.Errorf("missing tool parameters")
				}
				out, err := memoryTool.Execute(ctx, "memory", req.Params.Arguments)
				if err != nil {
					return nil, fmt.Errorf("execute memory tool: %w", err)
				}
				text := out.Output
				isError := out.Error != ""
				if isError {
					text = out.Error
				}
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: text}},
					IsError: isError,
				}, nil
			})

			log.Print("GoClaw MCP memory server ready (official Go SDK, stdio)")
			if err := server.Run(cmd.Context(), &mcp.StdioTransport{}); err != nil {
				return fmt.Errorf("run MCP server: %w", err)
			}
			return nil
		},
	}
}
