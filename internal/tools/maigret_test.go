package tools

import (
	"encoding/json"
	"testing"
)

func TestMaigretToolSchemaAndName(t *testing.T) {
	tool := &MaigretTool{}
	if tool.Name() != "maigret_username_search" { t.Fatalf("unexpected tool name: %s", tool.Name()) }
	var schema map[string]any
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil { t.Fatalf("invalid schema: %v", err) }
}

func TestMaigretUsernameValidation(t *testing.T) {
	for _, username := range []string{"alice_01", "public.handle", "name-123"} {
		if !maigretUsernamePattern.MatchString(username) { t.Errorf("expected %q to be accepted", username) }
	}
	for _, username := range []string{"", "../etc/passwd", "John Smith", "name@example.com", "0123456789", "a/b"} {
		if maigretUsernamePattern.MatchString(username) { t.Errorf("expected %q to be rejected", username) }
	}
}
