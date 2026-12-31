package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/sausheong/goclaw/internal/memory"
)

type MemoryTool struct { Manager *memory.Manager }
type memoryInput struct {
	Action string `json:"action"`
	ID string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
	Query string `json:"query,omitempty"`
}

var memoryIDPattern = regexp.MustCompile(`[^a-z0-9-]+`)

func (t *MemoryTool) Name() string { return "memory" }
func (t *MemoryTool) Description() string {
	return "Manage persistent long-term memory across conversations. Actions: save (store a useful fact/preference/project note), search (retrieve relevant memories), list (list saved memory titles). Save only durable, useful, non-sensitive facts. Never store passwords, API keys, tokens, or highly sensitive personal data."
}
func (t *MemoryTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["save","search","list"]},"id":{"type":"string","description":"Optional stable short ID for save"},"title":{"type":"string","description":"Short title for save"},"content":{"type":"string","description":"Memory content for save"},"query":{"type":"string","description":"Search query"}},"required":["action"]}`)
}
func (t *MemoryTool) Execute(ctx context.Context, raw json.RawMessage) (ToolResult,error) {
	if t.Manager == nil { return ToolResult{Error:"persistent memory is unavailable"},nil }
	var in memoryInput
	if err:=json.Unmarshal(raw,&in); err!=nil { return ToolResult{Error:fmt.Sprintf("invalid input: %v",err)},nil }
	switch in.Action {
	case "save":
		title:=strings.TrimSpace(in.Title); content:=strings.TrimSpace(in.Content)
		if title=="" || content=="" { return ToolResult{Error:"title and content are required"},nil }
		id:=strings.Trim(strings.ToLower(in.ID)," -")
		if id=="" { id=memoryIDPattern.ReplaceAllString(strings.ToLower(title),"-"); id=strings.Trim(id,"-") }
		if id=="" { return ToolResult{Error:"could not create a safe memory ID"},nil }
		if len(id)>64 { id=id[:64] }
		if err:=t.Manager.Save(id,"# "+title+"\n\n"+content); err!=nil { return ToolResult{Error:err.Error()},nil }
		return ToolResult{Output:fmt.Sprintf("Saved persistent memory: %s",title)},nil
	case "search":
		query:=strings.TrimSpace(in.Query); if query=="" { return ToolResult{Error:"query is required"},nil }
		entries:=t.Manager.Search(query,5); if len(entries)==0 { return ToolResult{Output:"No matching memories found."},nil }
		var b strings.Builder
		for _,e:=range entries { fmt.Fprintf(&b,"### %s\n%s\n\n",e.Title,e.Content) }
		return ToolResult{Output:b.String()},nil
	case "list":
		entries:=t.Manager.Entries(); if len(entries)==0 { return ToolResult{Output:"No saved memories yet."},nil }
		var b strings.Builder
		for _,e:=range entries { fmt.Fprintf(&b,"- %s (id: %s)\n",e.Title,e.ID) }
		return ToolResult{Output:b.String()},nil
	default:
		return ToolResult{Error:"action must be save, search, or list"},nil
	}
}
func RegisterMemory(reg *Registry, manager *memory.Manager) { if manager!=nil { reg.Register(&MemoryTool{Manager:manager}) } }
