package gateway

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sausheong/cortex"
	"github.com/sausheong/goclaw/internal/agent"
	"github.com/sausheong/goclaw/internal/config"
	"github.com/sausheong/goclaw/internal/llm"
	"github.com/sausheong/goclaw/internal/memory"
	"github.com/sausheong/goclaw/internal/session"
	"github.com/sausheong/goclaw/internal/skill"
	"github.com/sausheong/goclaw/internal/tools"
)

const maxDelegatedAgentTurns = 8

// AgentRunnerImpl runs at most one child agent at a time. Child agents receive
// only their own configured tool policy and cannot recursively call ask_agent.
type AgentRunnerImpl struct {
	providers    map[string]llm.LLMProvider
	config       *config.Config
	sessionStore *session.Store
	sender       tools.MessageSender
	skills       *skill.Loader
	memory       *memory.Manager
	cortex       *cortex.Cortex
	childSlot    chan struct{}
}

func NewAgentRunner(providers map[string]llm.LLMProvider, cfg *config.Config, sessionStore *session.Store) *AgentRunnerImpl {
	return &AgentRunnerImpl{
		providers: providers,
		config: cfg,
		sessionStore: sessionStore,
		childSlot: make(chan struct{}, 1),
	}
}

func (r *AgentRunnerImpl) SetSender(sender tools.MessageSender) { r.sender = sender }
func (r *AgentRunnerImpl) SetSkills(skills *skill.Loader) { r.skills = skills }
func (r *AgentRunnerImpl) SetMemory(mem *memory.Manager) { r.memory = mem }
func (r *AgentRunnerImpl) SetCortex(cx *cortex.Cortex) { r.cortex = cx }

func (r *AgentRunnerImpl) RunAgent(ctx context.Context, agentID, prompt string) (string, error) {
	if r.childSlot == nil {
		r.childSlot = make(chan struct{}, 1)
	}
	select {
	case r.childSlot <- struct{}{}:
		defer func() { <-r.childSlot }()
	case <-ctx.Done():
		return "", ctx.Err()
	default:
		return "", fmt.Errorf("another delegated agent is already running; retry after it finishes")
	}

	agentCfg, ok := r.config.GetAgent(agentID)
	if !ok {
		return "", fmt.Errorf("agent %q not found", agentID)
	}
	providerName, modelName := llm.ParseProviderModel(agentCfg.Model)
	provider, ok := r.providers[providerName]
	if !ok {
		return "", fmt.Errorf("provider %q not available for agent %q", providerName, agentID)
	}

	delegateToolReg := tools.NewRegistry()
	execPolicy := &tools.ExecPolicy{
		Level: r.config.Security.ExecApprovals.Level,
		Allowlist: r.config.Security.ExecApprovals.Allowlist,
	}
	tools.RegisterCoreTools(delegateToolReg, agentCfg.Workspace, execPolicy)
	if r.sender != nil {
		tools.RegisterSendMessage(delegateToolReg, r.sender)
	}

	var executor tools.Executor = delegateToolReg
	if len(agentCfg.Tools.Allow) > 0 || len(agentCfg.Tools.Deny) > 0 {
		executor = tools.NewFilteredRegistry(delegateToolReg, tools.Policy{
			Allow: agentCfg.Tools.Allow,
			Deny: agentCfg.Tools.Deny,
		})
	}
	sess := session.NewSession(agentID, fmt.Sprintf("delegate_%s", agentID))
	maxTurns := agentCfg.MaxTurns
	if maxTurns <= 0 || maxTurns > maxDelegatedAgentTurns {
		maxTurns = maxDelegatedAgentTurns
	}
	rt := &agent.Runtime{
		LLM: provider,
		Tools: executor,
		Session: sess,
		AgentID: agentCfg.ID,
		AgentName: agentCfg.Name,
		Model: modelName,
		Workspace: agentCfg.Workspace,
		MaxTurns: maxTurns,
		SystemPrompt: agentCfg.SystemPrompt,
		Skills: r.skills,
		Memory: r.memory,
		Cortex: r.cortex,
	}
	slog.Info("delegating to agent", "agent", agentID, "prompt_len", len(prompt), "max_turns", maxTurns)
	response, err := rt.RunSync(ctx, prompt, nil)
	if err != nil {
		return "", fmt.Errorf("agent %q execution failed: %w", agentID, err)
	}
	return response, nil
}

func (r *AgentRunnerImpl) AvailableAgents() []tools.AgentInfo {
	agents := r.config.Agents.List
	infos := make([]tools.AgentInfo, len(agents))
	for i, a := range agents {
		infos[i] = tools.AgentInfo{ID: a.ID, Name: a.Name}
	}
	return infos
}
