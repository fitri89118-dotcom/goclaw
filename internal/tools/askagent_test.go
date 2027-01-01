package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockAgentRunner struct {
	lastAgentID string
	lastPrompt string
	response string
	err error
	agents []AgentInfo
}

func (m *mockAgentRunner) RunAgent(ctx context.Context, agentID, prompt string) (string, error) {
	m.lastAgentID, m.lastPrompt = agentID, prompt
	return m.response, m.err
}
func (m *mockAgentRunner) AvailableAgents() []AgentInfo { return m.agents }

func assistantRunner() *mockAgentRunner {
	return &mockAgentRunner{response: "The answer is 42.", agents: []AgentInfo{{ID:"assistant", Name:"Assistant"}}}
}

func TestAskAgentToolNameAndSchema(t *testing.T) {
	tool := &AskAgentTool{}
	assert.Equal(t, "ask_agent", tool.Name())
	assert.True(t, json.Valid(tool.Parameters()))
	assert.Contains(t, string(tool.Parameters()), "expected_output")
	assert.Contains(t, string(tool.Parameters()), "constraints")
}

func TestAskAgentToolSuccessAndTaskContract(t *testing.T) {
	runner := assistantRunner()
	tool := &AskAgentTool{Runner: runner}
	input, _ := json.Marshal(askAgentInput{AgentID:"assistant", Prompt:"Investigate the issue", ExpectedOutput:"Findings and sources", Constraints:[]string{"Use public sources only"}})
	result, err := tool.Execute(context.Background(), input)
	require.NoError(t, err)
	assert.Empty(t, result.Error)
	assert.Equal(t, "The answer is 42.", result.Output)
	assert.Equal(t, "assistant", result.Metadata["agent_id"])
	assert.Equal(t, "completed", result.Metadata["status"])
	assert.Equal(t, false, result.Metadata["verified"])
	assert.Contains(t, runner.lastPrompt, "Expected output:")
	assert.Contains(t, runner.lastPrompt, "Findings and sources")
	assert.Contains(t, runner.lastPrompt, "Use public sources only")
}

func TestAskAgentToolRejectsUnknownAgent(t *testing.T) {
	runner := assistantRunner()
	tool := &AskAgentTool{Runner: runner}
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"missing","prompt":"test"}`))
	require.NoError(t, err)
	assert.Contains(t, result.Error, "not in the configured agent list")
	assert.Empty(t, runner.lastAgentID)
}

func TestAskAgentToolRejectsOversizedPrompt(t *testing.T) {
	runner := assistantRunner()
	tool := &AskAgentTool{Runner: runner}
	input, _ := json.Marshal(askAgentInput{AgentID:"assistant", Prompt:strings.Repeat("x", maxDelegationPromptBytes+1)})
	result, err := tool.Execute(context.Background(), input)
	require.NoError(t, err)
	assert.Contains(t, result.Error, "too large")
	assert.Empty(t, runner.lastAgentID)
}

func TestAskAgentToolRejectsEmptyResult(t *testing.T) {
	runner := assistantRunner()
	runner.response = "  "
	tool := &AskAgentTool{Runner: runner}
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"assistant","prompt":"test"}`))
	require.NoError(t, err)
	assert.Contains(t, result.Error, "empty result")
}

func TestAskAgentToolMissingFields(t *testing.T) {
	tool := &AskAgentTool{Runner: assistantRunner()}
	for _, input := range []string{`{"prompt":"test"}`, `{"agent_id":"assistant"}`} {
		result, err := tool.Execute(context.Background(), json.RawMessage(input))
		require.NoError(t, err)
		assert.NotEmpty(t, result.Error)
	}
}

func TestAskAgentToolNilRunnerAndInvalidJSON(t *testing.T) {
	tool := &AskAgentTool{}
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"assistant","prompt":"test"}`))
	require.NoError(t, err)
	assert.Contains(t, result.Error, "not available")
	result, err = tool.Execute(context.Background(), json.RawMessage(`{invalid`))
	require.NoError(t, err)
	assert.Contains(t, result.Error, "invalid input")
}

func TestAskAgentToolRunnerError(t *testing.T) {
	runner := assistantRunner()
	runner.err = errors.New("model overloaded")
	tool := &AskAgentTool{Runner: runner}
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"agent_id":"assistant","prompt":"test"}`))
	require.NoError(t, err)
	assert.Contains(t, result.Error, `agent "assistant" failed`)
	assert.Contains(t, result.Error, "model overloaded")
}

func TestAskAgentToolDescriptionListsAgents(t *testing.T) {
	runner := assistantRunner()
	desc := (&AskAgentTool{Runner:runner}).Description()
	assert.Contains(t, desc, "Available agents:")
	assert.Contains(t, desc, "assistant (Assistant)")
}

func TestRegisterAskAgent(t *testing.T) {
	reg := NewRegistry()
	RegisterAskAgent(reg, assistantRunner())
	tool, ok := reg.Get("ask_agent")
	assert.True(t, ok)
	assert.Equal(t, "ask_agent", tool.Name())
}
