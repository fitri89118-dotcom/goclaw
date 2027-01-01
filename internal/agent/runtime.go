package agent

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sausheong/cortex"
	cortexadapter "github.com/sausheong/goclaw/internal/cortex"
	"github.com/sausheong/goclaw/internal/llm"
	"github.com/sausheong/goclaw/internal/memory"
	"github.com/sausheong/goclaw/internal/session"
	"github.com/sausheong/goclaw/internal/skill"
	"github.com/sausheong/goclaw/internal/tools"
)

// EventType identifies the kind of agent event.
type EventType int

const (
	EventTextDelta EventType = iota
	EventToolCallStart
	EventToolResult
	EventDone
	EventError
	EventAborted
)

// AgentEvent is a single streaming event from the agent.
type AgentEvent struct {
	Type     EventType
	Text     string
	ToolCall *llm.ToolCall
	Result   *tools.ToolResult
	Error    error
}

// Runtime is the agent think-act loop.
type Runtime struct {
	LLM          llm.LLMProvider
	Tools        tools.Executor
	Session      *session.Session
	AgentID      string // agent identifier (e.g. "default", "coder")
	AgentName    string // human-readable name (e.g. "Assistant", "Coder")
	Model        string
	Workspace    string
	MaxTurns     int // safety limit for tool-use loops
	SystemPrompt string          // optional: inline system prompt (overrides IDENTITY.md)
	Skills       *skill.Loader   // optional: skill loader for selective injection
	Memory       *memory.Manager // optional: memory manager for context retrieval
	Cortex       *cortex.Cortex  // optional: Cortex knowledge graph for recall/ingest
}

// Run executes the agent loop for a user message, returning a channel of events.
// images is an optional slice of image attachments to include with the user message.
func (r *Runtime) Run(ctx context.Context, userMsg string, images []llm.ImageContent) (<-chan AgentEvent, error) {
	events := make(chan AgentEvent, 100)

	go func() {
		defer close(events)

		// Append user message to session (with optional images)
		if len(images) > 0 {
			var imgData []session.ImageData
			for _, img := range images {
				imgData = append(imgData, session.ImageData{
					MimeType: img.MimeType,
					Data:     base64.StdEncoding.EncodeToString(img.Data),
				})
			}
			r.Session.Append(session.UserMessageWithImagesEntry(userMsg, imgData))
		} else {
			r.Session.Append(session.UserMessageEntry(userMsg))
		}

		maxTurns := r.MaxTurns
		if maxTurns == 0 {
			maxTurns = 25
		}

		for turn := 0; turn < maxTurns; turn++ {
			// Check for cancellation at the top of each turn
			if ctx.Err() != nil {
				events <- AgentEvent{Type: EventAborted}
				return
			}

			// Assemble context with skills and memory
			systemPrompt := assembleSystemPrompt(r.Workspace, r.SystemPrompt, r.AgentID, r.AgentName, r.Tools.Names())

			// Inject relevant skills
			if r.Skills != nil {
				matched := r.Skills.MatchSkills(userMsg, 3)
				if extra := skill.FormatForPrompt(matched); extra != "" {
					systemPrompt += extra
				}
			}

			// Recall relevant excerpts from earlier sessions, scoped to this agent.
			if r.Session != nil {
				if prior := r.Session.SearchHistory(userMsg, 3); len(prior) > 0 {
					var b strings.Builder
					b.WriteString("\n\nRelevant excerpts from prior conversations (historical context; verify before treating as fact):")
					for _, item := range prior { fmt.Fprintf(&b, "\n- [%s, %s] %s", item.SessionKey, item.Role, item.Text) }
					systemPrompt += b.String()
				}
			}

			// Inject relevant memory
			if r.Memory != nil {
				memEntries := r.Memory.Search(userMsg, 3)
				if extra := memory.FormatForPrompt(memEntries); extra != "" {
					systemPrompt += extra
				}
				// Build a compact graph from saved categories/tags. This stays
				// local and lightweight, and labels shared-tag links explicitly.
				if graph := r.Memory.GraphContext(userMsg, 5); graph != "" {
					systemPrompt += graph
				}
				systemPrompt += "\n\nEvidence discipline: distinguish verified facts, user-reported claims, inferences, and disputed information. Never upgrade a report or inference into a verified fact. When recalling a memory, preserve its Source, Confidence, and Status metadata; if provenance is missing, say so rather than inventing it."
			}

			// Inject Cortex knowledge graph context
			if r.Cortex != nil {
				systemPrompt += cortexadapter.CortexHint
				results, err := r.Cortex.Recall(ctx, userMsg, cortex.WithLimit(5))
				if err != nil {
					slog.Debug("cortex recall error", "error", err)
				} else if extra := cortexadapter.FormatResults(results); extra != "" {
					systemPrompt += extra
				}
			}

			history := r.Session.History()
			msgs := assembleMessages(history)

			// Prune oversized tool results
			pruneToolResults(msgs, maxToolResultLen)

			toolDefs := r.Tools.ToolDefs()

			req := llm.ChatRequest{
				Model:        r.Model,
				Messages:     msgs,
				Tools:        toolDefs,
				MaxTokens:    8192,
				SystemPrompt: systemPrompt,
			}

			// Call LLM
			stream, err := r.LLM.ChatStream(ctx, req)
			if err != nil {
				events <- AgentEvent{Type: EventError, Error: fmt.Errorf("llm error: %w", err)}
				return
			}

			// Collect the response
			var textContent strings.Builder
			var toolCalls []llm.ToolCall

			for event := range stream {
				switch event.Type {
				case llm.EventTextDelta:
					textContent.WriteString(event.Text)
					events <- AgentEvent{Type: EventTextDelta, Text: event.Text}

				case llm.EventToolCallStart:
					events <- AgentEvent{Type: EventToolCallStart, ToolCall: event.ToolCall}

				case llm.EventToolCallDone:
					if event.ToolCall != nil {
						toolCalls = append(toolCalls, *event.ToolCall)
					}

				case llm.EventError:
					events <- AgentEvent{Type: EventError, Error: event.Error}
					return
				}
			}

			// Save assistant response to session
			if textContent.Len() > 0 {
				r.Session.Append(session.AssistantMessageEntry(textContent.String()))
			}

			// If no tool calls, we're done
			if len(toolCalls) == 0 {
				// Auto-ingest conversation into Cortex in background
				if r.Cortex != nil && textContent.Len() > 0 {
					cx := r.Cortex
					uMsg := userMsg
					aMsg := textContent.String()
					go cortexadapter.IngestConversation(context.Background(), cx, uMsg, aMsg)
				}
				events <- AgentEvent{Type: EventDone}
				return
			}

			// Save tool calls to session
			for _, tc := range toolCalls {
				r.Session.Append(session.ToolCallEntry(tc.ID, tc.Name, tc.Input, tc.ThoughtSignature))
			}

			// Execute tools
			for _, tc := range toolCalls {
				// Check for cancellation before each tool
				if ctx.Err() != nil {
					events <- AgentEvent{Type: EventAborted}
					return
				}

				slog.Info("executing agent tool", "tool", tc.Name, "turn", turn+1)

				result, err := r.Tools.Execute(ctx, tc.Name, tc.Input)
				if err != nil {
					result = tools.ToolResult{Error: err.Error()}
				}

				// Check for cancellation after tool execution
				if ctx.Err() != nil {
					events <- AgentEvent{Type: EventAborted}
					return
				}

				// Log tool result
				if result.Error != "" {
					slog.Error("agent tool failed", "tool", tc.Name, "error", result.Error)
				} else {
					slog.Info("agent tool completed", "tool", tc.Name, "output_bytes", len(result.Output))
					outPreview := result.Output
					if len(outPreview) > 500 {
						outPreview = outPreview[:500] + "...(truncated)"
					}
					slog.Debug("tool result", "tool", tc.Name, "id", tc.ID, "output_len", len(result.Output), "output", outPreview)
				}

				// Convert tool result images to session image data
				var imgData []session.ImageData
				for _, img := range result.Images {
					imgData = append(imgData, session.ImageData{
						MimeType: img.MimeType,
						Data:     base64.StdEncoding.EncodeToString(img.Data),
					})
				}

				// Save tool result to session
				r.Session.Append(session.ToolResultEntry(tc.ID, result.Output, result.Error, imgData))

				events <- AgentEvent{
					Type:     EventToolResult,
					ToolCall: &tc,
					Result:   &result,
				}
			}

			// Loop back for next LLM turn with tool results
		}

		events <- AgentEvent{
			Type:  EventError,
			Error: fmt.Errorf("agent exceeded maximum turns (%d)", maxTurns),
		}
	}()

	return events, nil
}

// RunSync is a convenience method that runs the agent and collects the full text response.
func (r *Runtime) RunSync(ctx context.Context, userMsg string, images []llm.ImageContent) (string, error) {
	events, err := r.Run(ctx, userMsg, images)
	if err != nil {
		return "", err
	}

	var response strings.Builder
	for event := range events {
		switch event.Type {
		case EventTextDelta:
			response.WriteString(event.Text)
		case EventError:
			return response.String(), event.Error
		}
	}

	return response.String(), nil
}
