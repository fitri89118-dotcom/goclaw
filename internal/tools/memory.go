package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/sausheong/goclaw/internal/memory"
)

type MemoryTool struct {
	Manager *memory.Manager
}

type memoryInput struct {
	Action     string   `json:"action"`
	ID         string   `json:"id,omitempty"`
	Title      string   `json:"title,omitempty"`
	Content    string   `json:"content,omitempty"`
	Query      string   `json:"query,omitempty"`
	Category   string   `json:"category,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Importance int      `json:"importance,omitempty"`
	Source string `json:"source,omitempty"`
	Confidence string `json:"confidence,omitempty"`
	Status string `json:"status,omitempty"`
}

var memoryIDPattern = regexp.MustCompile(`[^a-z0-9-]+`)

func (t *MemoryTool) Name() string { return "memory" }

func (t *MemoryTool) Description() string {
	return "Adaptive long-term memory. Actions: save (create or update a durable fact), search (retrieve relevant memories), list (show recent memory entries), delete (remove an entry by ID). For save, include category, tags, importance 1-5, and evidence metadata: source, confidence (high/medium/low), status (verified/reported/inferred/disputed). Keep verified facts separate from claims and inferences. Prefer updating the same stable ID instead of creating duplicates. Save only durable, useful, non-sensitive facts. Never store passwords, API keys, tokens, or highly sensitive personal data. Never claim a save succeeded unless the tool confirms it."
}

func (t *MemoryTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"action":{"type":"string","enum":["save","search","list","delete"]},
			"id":{"type":"string","description":"Stable ID used to update or delete an entry"},
			"title":{"type":"string","description":"Short descriptive title for save"},
			"content":{"type":"string","description":"Useful durable memory content"},
			"query":{"type":"string","description":"Search terms"},
			"category":{"type":"string","description":"preference, project, decision, fact, workflow, or lesson"},
			"tags":{"type":"array","items":{"type":"string"},"description":"A few short retrieval tags"},
			"importance":{"type":"integer","minimum":1,"maximum":5},
			"source":{"type":"string","description":"Evidence origin: user statement, document, URL, or observation"},
			"confidence":{"type":"string","enum":["high","medium","low"]},
			"status":{"type":"string","enum":["verified","reported","inferred","disputed"]}
		},
		"required":["action"]
	}`)
}

func safeMemoryID(raw string) string {
	id := strings.ToLower(strings.TrimSpace(raw))
	id = memoryIDPattern.ReplaceAllString(id, "-")
	id = strings.Trim(id, "-")
	if len(id) > 64 {
		id = strings.Trim(id[:64], "-")
	}
	return id
}

func memoryBody(content string) string {
	lines := strings.Split(content, "\n")
	var body []string
	seenBody := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !seenBody {
			if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(strings.ToLower(trimmed), "category:") || strings.HasPrefix(strings.ToLower(trimmed), "importance:") || strings.HasPrefix(strings.ToLower(trimmed), "tags:") || strings.HasPrefix(strings.ToLower(trimmed), "source:") || strings.HasPrefix(strings.ToLower(trimmed), "confidence:") || strings.HasPrefix(strings.ToLower(trimmed), "status:") || trimmed == "" {
				continue
			}
			seenBody = true
		}
		body = append(body, line)
	}
	return strings.TrimSpace(strings.Join(body, "\n"))
}

func normalizeMemoryText(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			space = false
		} else if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

func (t *MemoryTool) Execute(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	if t.Manager == nil {
		return ToolResult{Error: "persistent memory is unavailable"}, nil
	}

	var in memoryInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return ToolResult{Error: fmt.Sprintf("invalid input: %v", err)}, nil
	}

	switch in.Action {
	case "save":
		title := strings.TrimSpace(in.Title)
		body := strings.TrimSpace(in.Content)
		if title == "" || body == "" {
			return ToolResult{Error: "title and content are required"}, nil
		}
		if len(title) > 160 || len(body) > 12000 {
			return ToolResult{Error: "title or content is too long (limits: 160 and 12000 characters)"}, nil
		}
		id := safeMemoryID(in.ID)
		if id == "" {
			id = safeMemoryID(title)
		}
		if id == "" {
			return ToolResult{Error: "could not create a safe memory ID"}, nil
		}
		category := strings.TrimSpace(in.Category)
		if category == "" {
			category = "fact"
		}
		if len(category) > 40 {
			category = category[:40]
		}
		if in.Importance < 1 || in.Importance > 5 {
			in.Importance = 3
		}
		tags := make([]string, 0, min(len(in.Tags), 8))
		for _, tag := range in.Tags {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			if len(tag) > 32 {
				tag = tag[:32]
			}
			if len(tags) == 8 {
				break
			}
			tags = append(tags, tag)
		}

		// Avoid creating another entry when the exact same fact already exists.
		normalized := normalizeMemoryText(body)
		for _, existing := range t.Manager.Entries() {
			if existing.ID != id && normalized != "" && normalizeMemoryText(memoryBody(existing.Content)) == normalized {
				return ToolResult{Output: fmt.Sprintf("Equivalent memory already exists as %q; no duplicate was created.", existing.Title)}, nil
			}
		}

		var b strings.Builder
		fmt.Fprintf(&b, "# %s\n\nCategory: %s\nImportance: %d/5\n", title, category, in.Importance)
		source := strings.TrimSpace(in.Source); if len(source) > 500 { source = source[:500] }
		confidence := strings.ToLower(strings.TrimSpace(in.Confidence)); if confidence != "high" && confidence != "medium" && confidence != "low" { confidence = "medium" }
		status := strings.ToLower(strings.TrimSpace(in.Status)); if status != "verified" && status != "reported" && status != "inferred" && status != "disputed" { status = "reported" }
		if source != "" { fmt.Fprintf(&b, "Source: %s\n", source) }
		fmt.Fprintf(&b, "Confidence: %s\nStatus: %s\n", confidence, status)
		if len(tags) > 0 {
			fmt.Fprintf(&b, "Tags: %s\n", strings.Join(tags, ", "))
		}
		b.WriteString("\n")
		b.WriteString(body)
		if err := t.Manager.Save(id, b.String()); err != nil {
			return ToolResult{Error: err.Error()}, nil
		}
		return ToolResult{
			Output: fmt.Sprintf("Saved/updated memory %q (id: %s, category: %s, importance: %d/5).", title, id, category, in.Importance),
			Metadata: map[string]any{"id": id, "category": category, "importance": in.Importance, "tags": tags},
		}, nil

	case "search":
		query := strings.TrimSpace(in.Query)
		if query == "" {
			return ToolResult{Error: "query is required"}, nil
		}
		entries := t.Manager.Search(query, 5)
		if len(entries) == 0 {
			return ToolResult{Output: "No matching memories found."}, nil
		}
		var b strings.Builder
		for _, e := range entries {
			fmt.Fprintf(&b, "### %s (id: %s)\n%s\n\n", e.Title, e.ID, e.Content)
		}
		return ToolResult{Output: b.String()}, nil

	case "list":
		entries := t.Manager.Entries()
		if len(entries) == 0 {
			return ToolResult{Output: "No saved memories yet."}, nil
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].ModTime.After(entries[j].ModTime) })
		if len(entries) > 30 {
			entries = entries[:30]
		}
		var b strings.Builder
		for _, e := range entries {
			fmt.Fprintf(&b, "- %s (id: %s, updated: %s)\n", e.Title, e.ID, e.ModTime.UTC().Format("2006-01-02"))
		}
		return ToolResult{Output: b.String()}, nil

	case "delete":
		id := safeMemoryID(in.ID)
		if id == "" {
			return ToolResult{Error: "a valid memory ID is required for delete"}, nil
		}
		if err := t.Manager.Delete(id); err != nil {
			return ToolResult{Error: err.Error()}, nil
		}
		return ToolResult{Output: fmt.Sprintf("Deleted memory entry %q.", id)}, nil

	default:
		return ToolResult{Error: "action must be save, search, list, or delete"}, nil
	}
}

func RegisterMemory(reg *Registry, manager *memory.Manager) {
	if manager != nil {
		reg.Register(&MemoryTool{Manager: manager})
	}
}
