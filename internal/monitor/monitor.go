package monitor

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sausheong/goclaw/internal/channel"
	"github.com/sausheong/goclaw/internal/persistence"
)

type Sender interface {
	SendToChannel(context.Context, string, string, string) error
}

type Monitor struct {
	store *persistence.Store
	sender Sender
	telegramStatus func() channel.ChannelStatus
	providerCount int
	notifyChatID string
	mu sync.Mutex
	lastState map[string]string
	lastProviderFailure time.Time
	lastProviderError string
	lastProviderAlert time.Time
}

func New(store *persistence.Store, sender Sender, telegramStatus func() channel.ChannelStatus, providerCount int) *Monitor {
	return &Monitor{
		store: store,
		sender: sender,
		telegramStatus: telegramStatus,
		providerCount: providerCount,
		notifyChatID: strings.TrimSpace(os.Getenv("TELEGRAM_NOTIFY_CHAT_ID")),
		lastState: make(map[string]string),
	}
}

// Start runs lightweight dependency checks without making billable AI requests.
func (m *Monitor) Start(ctx context.Context) {
	if m == nil { return }
	go func() {
		m.check(ctx)
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done(): return
			case <-ticker.C: m.check(ctx)
			}
		}
	}()
	slog.Info("self-monitor started", "interval", "2m", "provider_count", m.providerCount)
}

// ReportProviderFailure is called when an agent run fails before producing a response.
func (m *Monitor) ReportProviderFailure(err error) {
	if m == nil || err == nil { return }
	m.mu.Lock()
	m.lastProviderFailure = time.Now()
	m.lastProviderError = err.Error()
	m.lastState["ai_provider"] = "recent execution failure: " + err.Error()
	shouldAlert := time.Since(m.lastProviderAlert) >= 10*time.Minute
	if shouldAlert { m.lastProviderAlert = time.Now() }
	m.mu.Unlock()
	slog.Error("self-monitor detected AI execution failure", "error", err)
	if shouldAlert { m.notify("AI provider/agent execution reported an error: " + err.Error()) }
}

func (m *Monitor) check(ctx context.Context) {
	if m.telegramStatus != nil {
		status := string(m.telegramStatus())
		if status == "" { status = "unknown" }
		m.transition(ctx, "telegram", status, status == string(channel.StatusConnected))
	}
	if m.store == nil {
		m.transition(ctx, "supabase", "not_configured", false)
	} else if err := m.store.Ping(); err != nil {
		m.transition(ctx, "supabase", "error: "+err.Error(), false)
	} else {
		m.transition(ctx, "supabase", "connected", true)
	}
	m.mu.Lock()
	lastFailure, failure := m.lastProviderFailure, m.lastProviderError
	m.mu.Unlock()
	if m.providerCount == 0 {
		m.transition(ctx, "ai_provider", "no providers configured", false)
	} else if !lastFailure.IsZero() && time.Since(lastFailure) < 10*time.Minute {
		m.transition(ctx, "ai_provider", "recent execution failure: "+failure, false)
	} else {
		m.transition(ctx, "ai_provider", fmt.Sprintf("%d provider(s) configured; no recent execution error", m.providerCount), true)
	}
}

func (m *Monitor) transition(ctx context.Context, component, state string, healthy bool) {
	m.mu.Lock()
	previous, seen := m.lastState[component]
	m.lastState[component] = state
	m.mu.Unlock()
	if seen && previous == state { return }
	if healthy {
		slog.Info("self-monitor status", "component", component, "status", state)
		if seen && previous != "" { m.notify(component + " recovered: " + state) }
		return
	}
	slog.Warn("self-monitor detected degraded component", "component", component, "status", state)
	m.notify(component + " degraded: " + state)
}

func (m *Monitor) notify(message string) {
	if m.sender == nil || m.notifyChatID == "" { return }
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := m.sender.SendToChannel(ctx, "telegram", m.notifyChatID, "🛡️ GoClaw Self-Monitor\n"+message); err != nil {
		slog.Warn("self-monitor Telegram alert failed", "error", err)
	}
}
