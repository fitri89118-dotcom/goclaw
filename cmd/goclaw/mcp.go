package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/sausheong/goclaw/internal/config"
	"github.com/sausheong/goclaw/internal/memory"
	"github.com/sausheong/goclaw/internal/tools"
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func mcpResponse(id json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc":"2.0","id":id,"result":result}
}

func mcpError(id json.RawMessage, code int, message string) map[string]any {
	return map[string]any{"jsonrpc":"2.0","id":id,"error":map[string]any{"code":code,"message":message}}
}

// mcpCmd implements the small MCP stdio surface directly with the Go standard
// library. Keeping it dependency-free avoids adding a second runtime or SDK
// dependency to the 512 MB Render deployment.
func mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use:"mcp",
		Short:"Run GoClaw's MCP memory server over stdio",
		RunE:func(cmd *cobra.Command,args []string) error {
			manager:=memory.NewManager(filepath.Join(config.DefaultDataDir(),"memory"))
			if err:=manager.Load(); err!=nil { return fmt.Errorf("load memory: %w",err) }
			memoryTool:=&tools.MemoryTool{Manager:manager}
			scanner:=bufio.NewScanner(os.Stdin)
			scanner.Buffer(make([]byte,4096),1024*1024)
			writer:=bufio.NewWriter(os.Stdout)
			write:=func(v any) error { b,err:=json.Marshal(v); if err!=nil{return err}; if _,err=writer.Write(append(b,'\n'));err!=nil{return err};return writer.Flush() }
			log.Print("GoClaw MCP memory server ready (stdio)")
			for scanner.Scan() {
				var req mcpRequest
				if err:=json.Unmarshal(scanner.Bytes(),&req);err!=nil { continue }
				if len(req.ID)==0 || string(req.ID)=="null" { continue }
				var result any
				switch req.Method {
				case "initialize":
					result=map[string]any{
						"protocolVersion":"2025-06-18",
						"capabilities":map[string]any{"tools":map[string]any{}},
						"serverInfo":map[string]any{"name":"goclaw-memory","version":version},
					}
				case "ping":
					result=map[string]any{}
				case "tools/list":
					result=map[string]any{"tools":[]any{map[string]any{
						"name":"memory",
						"description":"Search, save, list, or delete durable GoClaw memories. Include source, confidence, and status when saving evidence.",
						"inputSchema":json.RawMessage(memoryTool.Parameters()),
					}}}
				case "tools/call":
					var params struct { Name string `json:"name"`; Arguments json.RawMessage `json:"arguments"` }
					if err:=json.Unmarshal(req.Params,&params);err!=nil { if err:=write(mcpError(req.ID,-32602,"invalid tool arguments"));err!=nil{return err};continue }
					if params.Name!="memory" { if err:=write(mcpError(req.ID,-32602,"unknown tool"));err!=nil{return err};continue }
					out,err:=memoryTool.Execute(context.Background(),params.Arguments)
					if err!=nil { if err:=write(mcpError(req.ID,-32000,err.Error()));err!=nil{return err};continue }
					if out.Error!="" { result=map[string]any{"content":[]any{map[string]any{"type":"text","text":out.Error}},"isError":true} } else { result=map[string]any{"content":[]any{map[string]any{"type":"text","text":out.Output}}} }
				default:
					if err:=write(mcpError(req.ID,-32601,"method not found"));err!=nil{return err};continue
				}
				if err:=write(mcpResponse(req.ID,result));err!=nil{return err}
			}
			return scanner.Err()
		},
	}
}
