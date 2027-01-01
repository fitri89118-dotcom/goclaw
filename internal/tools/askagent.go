package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	maxDelegationPromptBytes = 12000
	delegationTimeout        = 2 * time.Minute
)

// AgentRunner is the interface for delegating tasks to other agents.
type AgentRunner interface {
	RunAgent(ctx context.Context, agentID, prompt string) (string, error)
	AvailableAgents() []AgentInfo
}

// AgentInfo is a summary of an available agent.
type AgentInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AskAgentTool delegates one bounded task to another agent.
type AskAgentTool struct {
	Runner AgentRunner
}

type askAgentInput struct {
	AgentID       string   `json:"agent_id"`
	Prompt        string   `json:"prompt"`
	ExpectedOutput string  `json:"expected_output,omitempty"`
	Constraints   []string `json:"constraints,omitempty"`
}

func (t *AskAgentTool) Name() string { return "ask_agent" }

func (t *AskAgentTool) Description() string {
	var b strings.Builder
	b.WriteString("Delegate a focused subtask to one specialist agent. Provide a clear objective in prompt, optionally define expected_output and constraints. The child agent runs with its own configured tool permissions and cannot delegate again. Use the returned result as supporting work, not as automatically verified fact.")
	if t.Runner != nil {
		agents := t.Runner.AvailableAgents()
		if len(agents) > 0 {
			b.WriteString("\n\nAvailable agents:")
			for _, a := range agents {
				if a.Name != "" {
					fmt.Fprintf(&b, "\n- %s (%s)", a.ID, a.Name)
				} else {
					fmt.Fprintf(&b, "\n- %s", a.ID)
				}
			}
		}
	}
	return b.String()
}

func (t *AskAgentTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
		"type":"object",
		"properties":{
			"agent_id":{"type":"string","description":"Configured target agent ID"},
			"prompt":{"type":"string","description":"Specific task and context for the child agent"},
			"expected_output":{"type":"string","description":"Optional shape or sections expected in the response"},
			"constraints":{"type":"array","items":{"type":"string"},"description":"Optional limits, safety rules, or sources to use"}
		},
		"required":["agent_id","prompt"]
	}`)
}

func (t *AskAgentTool) Execute(ctx context.Context, input json.RawMessage) (ToolResult, error) {
	var in askAgentInput
	if err := json.Unmarshal(input, &in); err != nil {
		return ToolResult{Error: fmt.Sprintf("invalid input: %v", err)}, nil
	}
	in.AgentID = strings.TrimSpace(in.AgentID)
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.AgentID == "" {
		return ToolResult{Error: "agent_id is required"}, nil
	}
	if in.Prompt == "" {
		return ToolResult{Error: "prompt is required"}, nil
	}
	if t.Runner == nil {
		return ToolResult{Error: "agent delegation is not available"}, nil
	}
	known := false
	for _, a := range t.Runner.AvailableAgents() {
		if a.ID == in.AgentID {
			known = true
			break
		}
	}
	if !known {
		return ToolResult{Error: fmt.Sprintf("agent %q is not in the configured agent list", in.AgentID)}, nil
	}

	var task strings.Builder
	task.WriteString("Delegated task:\n")
	task.WriteString(in.Prompt)
	if in.ExpectedOutput != "" {
		task.WriteString("\n\nExpected output:\n")
		task.WriteString(strings.TrimSpace(in.ExpectedOutput))
	}
	if len(in.Constraints) > 0 {
		task.WriteString("\n\nConstraints:")
		for _, constraint := range in.Constraints {
			if strings.TrimSpace(constraint) != "" {
				task.WriteString("\n- ")
				task.WriteString(strings.TrimSpace(constraint))
			}
		}
	}
	prompt := task.String()
	if len(prompt) > maxDelegationPromptBytes {
		return ToolResult{Error: fmt.Sprintf("delegated task is too large (maximum %d bytes)", maxDelegationPromptBytes)}, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, delegationTimeout)
	defer cancel()
	response, err := t.Runner.RunAgent(runCtx, in.AgentID, prompt)
	if err != nil {
		return ToolResult{Error: fmt.Sprintf("agent %q failed: %v", in.AgentID, err)}, nil
	}
	if strings.TrimSpace(response) == "" {
		return ToolResult{Error: fmt.Sprintf("agent %q returned an empty result", in.AgentID)}, nil
	}
	return ToolResult{
		Output: response,
		Metadata: map[string]any{
			"agent_id": in.AgentID,
			"status": "completed",
			"result_format": "text",
			"verified": false,
		},
	}, nil
}
