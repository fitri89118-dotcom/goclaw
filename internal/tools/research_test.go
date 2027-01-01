package tools

import (
	"encoding/json"
	"testing"
)

func TestWebsiteResearchToolSchemaAndName(t *testing.T) {
	tool := &WebsiteResearchTool{}
	if tool.Name() != "research_website" {
		t.Fatalf("unexpected tool name: %s", tool.Name())
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("invalid schema: %v", err)
	}
	required, ok := schema["required"].([]any)
	if !ok || len(required) != 2 || required[0] != "url" || required[1] != "task" {
		t.Fatalf("unexpected required fields: %#v", schema["required"])
	}
}

func TestWebsiteResearchToolRequiresURLAndTask(t *testing.T) {
	tool := &WebsiteResearchTool{}
	result, err := tool.Execute(t.Context(), json.RawMessage(`{"url":"https://example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Error == "" {
		t.Fatal("expected validation error when task is missing")
	}
}
