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

type mcpMemoryInput struct {
	Action string `json:"action" jsonschema:"save, search, list, or delete"`
	ID string `json:"id,omitempty" jsonschema:"stable memory ID for save or delete"`
	Title string `json:"title,omitempty" jsonschema:"short title for a saved memory"`
	Content string `json:"content,omitempty" jsonschema:"durable information to save"`
	Query string `json:"query,omitempty" jsonschema:"terms to search for"`
	Category string `json:"category,omitempty" jsonschema:"preference, project, decision, fact, workflow, or lesson"`
	Tags []string `json:"tags,omitempty" jsonschema:"retrieval tags"`
	Importance int `json:"importance,omitempty" jsonschema:"importance from 1 to 5"`
	Source string `json:"source,omitempty" jsonschema:"origin of the evidence, such as user statement or URL"`
	Confidence string `json:"confidence,omitempty" jsonschema:"high, medium, or low"`
	Status string `json:"status,omitempty" jsonschema:"verified, reported, inferred, or disputed"`
}

type mcpMemoryOutput struct { Result string `json:"result"` }

// mcpCmd exposes GoClaw's existing persistent memory as an official MCP tool.
// It runs on stdio so it adds no background process or RAM cost to the Telegram service.
func mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use: "mcp",
		Short: "Run GoClaw's MCP memory server over stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			manager := memory.NewManager(filepath.Join(config.DefaultDataDir(), "memory"))
			if err := manager.Load(); err != nil { return fmt.Errorf("load memory: %w", err) }
			memoryTool := &tools.MemoryTool{Manager: manager}
			server := mcp.NewServer(&mcp.Implementation{Name: "goclaw-memory", Version: version}, nil)
			mcp.AddTool(server, &mcp.Tool{
				Name: "memory",
				Description: "Search, save, list, or delete durable GoClaw memories. Include source and confidence when saving evidence.",
			}, func(ctx context.Context, req *mcp.CallToolRequest, input mcpMemoryInput) (*mcp.CallToolResult, mcpMemoryOutput, error) {
				raw, err := json.Marshal(input)
				if err != nil { return nil, mcpMemoryOutput{}, err }
				result, err := memoryTool.Execute(ctx, raw)
				if err != nil { return nil, mcpMemoryOutput{}, err }
				if result.Error != "" { return nil, mcpMemoryOutput{Result: result.Error}, nil }
				return nil, mcpMemoryOutput{Result: result.Output}, nil
			})
			log.Printf("GoClaw MCP memory server ready (stdio)")
			return server.Run(cmd.Context(), &mcp.StdioTransport{})
		},
	}
}
