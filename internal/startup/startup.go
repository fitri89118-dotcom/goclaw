// Package startup provides shared gateway startup logic used by both the
// CLI (cmd/goclaw) and the menu bar app (cmd/goclaw-app).
package startup

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sausheong/cortex"
	"github.com/sausheong/goclaw/internal/agent"
	"github.com/sausheong/goclaw/internal/channel"
	"github.com/sausheong/goclaw/internal/config"
	cortexadapter "github.com/sausheong/goclaw/internal/cortex"
	"github.com/sausheong/goclaw/internal/cron"
	"github.com/sausheong/goclaw/internal/gateway"
	"github.com/sausheong/goclaw/internal/heartbeat"
	"github.com/sausheong/goclaw/internal/llm"
	"github.com/sausheong/goclaw/internal/memory"
	"github.com/sausheong/goclaw/internal/monitor"
	"github.com/sausheong/goclaw/internal/persistence"
	"github.com/sausheong/goclaw/internal/router"
	"github.com/sausheong/goclaw/internal/session"
	"github.com/sausheong/goclaw/internal/skill"
	"github.com/sausheong/goclaw/internal/tools"
)

// Result holds the running gateway components.
type Result struct {
	Server    *gateway.Server
	Config    *config.Config
	Cleanup   func() // call to gracefully shut down everything
}

// ResolveProviderOpts builds ProviderOptions for a given provider name,
// merging config file settings with environment variables.
// Env vars take precedence over config values.
func ResolveProviderOpts(name string, cfg *config.Config) llm.ProviderOptions {
	pcfg := cfg.GetProvider(name)
	opts := llm.ProviderOptions{
		APIKey:  pcfg.APIKey,
		BaseURL: pcfg.BaseURL,
		Kind:    pcfg.Kind,
	}

	envPrefix := strings.ToUpper(name)
	if v := os.Getenv(envPrefix + "_API_KEY"); v != "" {
		opts.APIKey = v
	}
	if v := os.Getenv(envPrefix + "_AUTH_TOKEN"); v != "" {
		opts.APIKey = v
	}
	if v := os.Getenv(envPrefix + "_BASE_URL"); v != "" {
		opts.BaseURL = v
	}

	return opts
}

// InitProviders creates LLM providers from config.
func InitProviders(cfg *config.Config) map[string]llm.LLMProvider {
	providers := make(map[string]llm.LLMProvider)

	needed := make(map[string]bool)
	for _, a := range cfg.Agents.List {
		provName, _ := llm.ParseProviderModel(a.Model)
		if provName != "" {
			needed[provName] = true
		}
		for _, fb := range a.Fallbacks {
			provName, _ = llm.ParseProviderModel(fb)
			if provName != "" {
				needed[provName] = true
			}
		}
	}

	for name := range needed {
		opts := ResolveProviderOpts(name, cfg)

		if opts.APIKey == "" {
			slog.Warn("no API key for provider, skipping", "provider", name)
			continue
		}

		if opts.BaseURL != "" {
			slog.Info("using custom base URL for provider", "provider", name, "base_url", opts.BaseURL)
		}

		p, err := llm.NewProvider(name, opts)
		if err != nil {
			slog.Error("failed to create provider", "provider", name, "error", err)
			continue
		}
		providers[name] = p
	}

	// Wrap each configured agent's primary model with ordered, lightweight failover.
	// Fallbacks are attempted only when the current provider fails before producing output.
	for _, agentCfg := range cfg.Agents.List {
		if len(agentCfg.Fallbacks) == 0 {
			continue
		}
		primaryName, _ := llm.ParseProviderModel(agentCfg.Model)
		primary, ok := providers[primaryName]
		if !ok {
			slog.Warn("primary provider unavailable; cannot enable fallback chain", "agent", agentCfg.ID, "provider", primaryName)
			continue
		}
		providers[primaryName] = llm.NewFallbackProvider(agentCfg.Model, primary, agentCfg.Fallbacks, providers)
		slog.Info("LLM fallback chain enabled", "agent", agentCfg.ID, "fallback_count", len(agentCfg.Fallbacks))
	}

	return providers
}

// CronSchedulerAdapter adapts cron.Scheduler to the tools.JobScheduler interface.
type CronSchedulerAdapter struct {
	Scheduler    *cron.Scheduler
	Ctx          context.Context
	AgentFactory func(name string) func(context.Context, string) (string, error)
	OutputFn     cron.OutputFunc
	StorePath    string
	RemoteStore  *persistence.Store
}

type persistedCronJob struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Prompt   string `json:"prompt"`
	Paused   bool   `json:"paused"`
}

// persist writes only job definitions (never runtime state or credentials).
// The file is best-effort persistence; Render Free can discard its filesystem
// on a new deployment, so users must not treat it as durable cloud storage.
func (a *CronSchedulerAdapter) persist() error {
	if a.StorePath == "" || a.Scheduler == nil {
		return nil
	}
	jobs := a.Scheduler.Jobs()
	defs := make([]persistedCronJob, 0, len(jobs))
	for _, job := range jobs {
		defs = append(defs, persistedCronJob{Name: job.Name, Schedule: job.Schedule, Prompt: job.Prompt, Paused: job.Paused})
	}
	data, err := json.MarshalIndent(defs, "", "  ")
	if err != nil {
		return fmt.Errorf("encode scheduled jobs: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(a.StorePath), 0o700); err != nil {
		return fmt.Errorf("create scheduled-job directory: %w", err)
	}
	tmp := a.StorePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write scheduled jobs: %w", err)
	}
	if err := os.Rename(tmp, a.StorePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace scheduled jobs: %w", err)
	}
	if a.RemoteStore != nil {
		for _, def := range defs {
			if err := a.RemoteStore.SaveCronJob(persistence.CronJob{Name: def.Name, Schedule: def.Schedule, Prompt: def.Prompt, Paused: def.Paused}); err != nil {
				return fmt.Errorf("persist cron job %q to Supabase: %w", def.Name, err)
			}
		}
	}
	return nil
}

// LoadPersisted restores dynamic job definitions after startup. Existing
// config-defined jobs win when names collide.
func (a *CronSchedulerAdapter) LoadPersisted() error {
	if a.StorePath == "" && a.RemoteStore == nil { return nil }
	var defs []persistedCronJob
	if a.RemoteStore != nil {
		remoteJobs, err := a.RemoteStore.LoadCronJobs()
		if err != nil {
			slog.Warn("could not load cron jobs from Supabase; trying local cache", "error", err)
		} else {
			for _, job := range remoteJobs {
				defs = append(defs, persistedCronJob{Name:job.Name, Schedule:job.Schedule, Prompt:job.Prompt, Paused:job.Paused})
			}
		}
	}
	if a.StorePath != "" {
		data, err := os.ReadFile(a.StorePath)
		if err == nil {
			if len(data) > 256*1024 { return fmt.Errorf("scheduled-job file exceeds 256 KiB safety limit") }
			var local []persistedCronJob
			if err := json.Unmarshal(data, &local); err != nil { return fmt.Errorf("parse scheduled jobs: %w", err) }
			defs = append(defs, local...)
		} else if !os.IsNotExist(err) {
			slog.Warn("could not read local cron cache", "error", err)
		}
	}
	if len(defs) > 100 { defs = defs[:100] }
	existing := make(map[string]bool)
	for _, job := range a.Scheduler.Jobs() { existing[job.Name] = true }
	var paused []string
	restored := 0
	for _, def := range defs {
		name := strings.TrimSpace(def.Name)
		if name == "" || len(name) > 80 || len(def.Prompt) > 12000 || existing[name] || a.AgentFactory == nil { continue }
		if err := a.Scheduler.Add(cron.Job{Name:name, Schedule:def.Schedule, Prompt:def.Prompt, AgentFn:a.AgentFactory(name), OutputFn:a.OutputFn}); err != nil {
			slog.Warn("skipping invalid persisted cron job", "job", name, "error", err)
			continue
		}
		existing[name] = true
		restored++
		if def.Paused { paused = append(paused, name) }
	}
	if len(a.Scheduler.Jobs()) > 0 { a.Scheduler.Start(a.Ctx) }
	for _, name := range paused {
		if err := a.Scheduler.Pause(name); err != nil { slog.Warn("could not restore paused cron job", "job", name, "error", err) }
	}
	if err := a.persist(); err != nil { slog.Warn("could not refresh cron persistence", "error", err) }
	slog.Info("persisted cron jobs restored", "count", restored, "source", "local+supabase")
	return nil
}

func (a *CronSchedulerAdapter) AddJob(name, schedule, prompt string) error {
	var agentFn func(context.Context, string) (string, error)
	if a.AgentFactory != nil {
		agentFn = a.AgentFactory(name)
	} else {
		agentFn = func(ctx context.Context, p string) (string, error) {
			slog.Info("dynamic cron job executed (no agent)", "name", name)
			return "OK", nil
		}
	}

	err := a.Scheduler.Add(cron.Job{
		Name:     name,
		Schedule: schedule,
		Prompt:   prompt,
		AgentFn:  agentFn,
		OutputFn: a.OutputFn,
	})
	if err != nil {
		return err
	}
	a.Scheduler.Start(a.Ctx)
	if err := a.persist(); err != nil {
		slog.Warn("scheduled job is active but could not be persisted", "job", name, "error", err)
	}
	return nil
}

func (a *CronSchedulerAdapter) RemoveJob(name string) error {
	if err := a.Scheduler.Remove(name); err != nil {
		return err
	}
	if a.RemoteStore != nil {
		if err := a.RemoteStore.DeleteCronJob(name); err != nil { slog.Warn("could not remove cron job from Supabase", "job", name, "error", err) }
	}
	return a.persist()
}

func (a *CronSchedulerAdapter) ListJobs() []tools.JobInfo {
	jobs := a.Scheduler.Jobs()
	infos := make([]tools.JobInfo, len(jobs))
	for i, j := range jobs {
		infos[i] = tools.JobInfo{
			Name:     j.Name,
			Schedule: j.Schedule,
			Prompt:   j.Prompt,
			Paused:   j.Paused,
		}
	}
	return infos
}

func (a *CronSchedulerAdapter) PauseJob(name string) error {
	if err := a.Scheduler.Pause(name); err != nil {
		return err
	}
	return a.persist()
}

func (a *CronSchedulerAdapter) ResumeJob(name string) error {
	if err := a.Scheduler.Resume(name); err != nil {
		return err
	}
	return a.persist()
}

func (a *CronSchedulerAdapter) UpdateJobSchedule(name, schedule string) error {
	if err := a.Scheduler.UpdateSchedule(name, schedule); err != nil {
		return err
	}
	return a.persist()
}

// Options configures gateway startup behavior.
type Options struct {
	// ConnectTimeout is the per-channel connect timeout. Zero means no
	// timeout (channels block until connected). Set this for headless
	// environments where interactive channel setup is not possible.
	ConnectTimeout time.Duration
}


 // cronNotifyOutput delivers completed scheduled reports to the configured Telegram chat.
 // Set TELEGRAM_NOTIFY_CHAT_ID in the hosting environment to enable notifications.
 func cronNotifyOutput(sender *gateway.ChannelManager) cron.OutputFunc {
 	return func(jobName, response string) {
 		chatID := strings.TrimSpace(os.Getenv("TELEGRAM_NOTIFY_CHAT_ID"))
 		if chatID == "" {
 			slog.Warn("scheduled report completed but TELEGRAM_NOTIFY_CHAT_ID is not set", "job", jobName)
 			return
 		}
 		message := fmt.Sprintf("📡 GoClaw Monitor — %s\n\n%s", jobName, response)
 		if err := sender.SendToChannel(context.Background(), "telegram", chatID, message); err != nil {
 			slog.Error("failed to deliver scheduled Telegram report", "job", jobName, "error", err)
 		}
 	}
 }

// StartGateway starts the full gateway server and returns the result.
// The caller is responsible for calling Result.Cleanup() on shutdown and
// starting the HTTP server via Result.Server.Start() in a goroutine.
func StartGateway(configPath, version string, opts ...Options) (*Result, error) {
	var opt Options
	if len(opts) > 0 {
		opt = opts[0]
	}
	// Install a tee log handler that captures entries for the /logs page
	// while forwarding to a stderr handler. We create a fresh TextHandler
	// rather than using slog.Default().Handler() because in Go 1.22+ the
	// default handler routes through log.Logger which routes back through
	// slog.Default(), creating a deadlock when LogBuffer replaces it.
	logBuf := gateway.NewLogBuffer(2000, slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(slog.New(logBuf))

	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	// Ensure data directories exist
	dataDir := config.DefaultDataDir()
	remoteStore := persistence.NewStore()
	if remoteStore != nil { slog.Info("Supabase reliability storage enabled", "cron_table", "goclaw_cron_jobs", "memory_backup_table", "goclaw_memory_backups") }
	os.MkdirAll(filepath.Join(dataDir, "sessions"), 0o755)
	os.MkdirAll(filepath.Join(dataDir, "memory"), 0o755)
	os.MkdirAll(filepath.Join(dataDir, "skills"), 0o755)

	// Init components
	providers := InitProviders(cfg)
	sessionStore := session.NewStore(filepath.Join(dataDir, "sessions"))
	toolReg := tools.NewRegistry()
	execPolicy := &tools.ExecPolicy{
		Level:     cfg.Security.ExecApprovals.Level,
		Allowlist: cfg.Security.ExecApprovals.Allowlist,
	}
	tools.RegisterCoreTools(toolReg, "", execPolicy)
	mcpConnectCtx, cancelMCPConnect := context.WithTimeout(context.Background(), 45*time.Second)
	mcpTools, err := tools.ConnectMCPServers(mcpConnectCtx, cfg.MCP.Servers)
	cancelMCPConnect()
	if err != nil {
		return nil, fmt.Errorf("initialize MCP tools: %w", err)
	}
	mcpTools.Register(toolReg)

	// Init skill loader
	skillLoader := skill.NewLoader()
	skillDirs := []string{filepath.Join(dataDir, "skills")}
	for _, a := range cfg.Agents.List {
		skillDirs = append(skillDirs, filepath.Join(a.Workspace, "skills"))
	}
	if err := skillLoader.LoadFrom(skillDirs...); err != nil {
		slog.Warn("failed to load skills", "error", err)
	}

	// Init memory manager
	var memMgr *memory.Manager
	if cfg.Memory.Enabled {
		memMgr = memory.NewManager(filepath.Join(dataDir, "memory"))
		if err := memMgr.Load(); err != nil {
			slog.Warn("failed to load memory", "error", err)
		}
		if remoteStore != nil {
			cloudEntries, err := remoteStore.LoadMemoryBackup()
			if err != nil {
				slog.Warn("could not restore memory backup from Supabase", "error", err)
			} else if len(cloudEntries) > 0 {
				restore := make([]memory.Entry, 0, len(cloudEntries))
				for _, entry := range cloudEntries {
					restore = append(restore, memory.Entry{ID:entry.ID, Title:entry.Title, Content:entry.Content, ModTime:entry.ModTime})
				}
				if err := memMgr.Restore(restore); err != nil { slog.Warn("could not restore memory entries", "error", err) } else {
					slog.Info("memory entries restored from Supabase", "count", len(restore))
				}
			}
		}
	}

	// Init Cortex knowledge graph
	var cx *cortex.Cortex
	if cfg.Cortex.Enabled {
		openaiOpts := ResolveProviderOpts("openai", cfg)
		var initErr error
		cx, initErr = cortexadapter.Init(cfg.Cortex, openaiOpts.APIKey)
		if initErr != nil {
			slog.Warn("failed to init cortex", "error", initErr)
		}
	}

	// Init WebSocket handler
	wsHandler := gateway.NewWebSocketHandler(providers, toolReg, sessionStore, cfg)
	wsHandler.SetSkills(skillLoader)
	wsHandler.SetMemory(memMgr)
	wsHandler.SetCortex(cx)

	// Init message router
	fallbackAgent := "default"
	if len(cfg.Agents.List) > 0 {
		fallbackAgent = cfg.Agents.List[0].ID
	}
	msgRouter := router.NewRouter(cfg.Bindings, fallbackAgent)

	// Init channel manager
	chanMgr := gateway.NewChannelManager(msgRouter, providers, toolReg, sessionStore, cfg, cfg.Security.DMPolicy.UnknownSenders)
	chanMgr.SetSkills(skillLoader)
	chanMgr.SetMemory(memMgr)
	chanMgr.SetCortex(cx)
	if opt.ConnectTimeout > 0 {
		chanMgr.SetConnectTimeout(opt.ConnectTimeout)
	}

	// Register Telegram channel if configured
	if cfg.Channels.Telegram.Token != "" {
		tgChan := channel.NewTelegramChannel(
			cfg.Channels.Telegram.Token,
			cfg.Security.GroupPolicy.RequireMention,
		)
		chanMgr.Register(tgChan)
		slog.Info("telegram channel registered")
	}

	// Register WhatsApp channel if configured
	waDBPath := cfg.Channels.WhatsApp.DBPath
	if waDBPath == "" {
		defaultDB := filepath.Join(dataDir, "whatsapp.db")
		if _, err := os.Stat(defaultDB); err == nil {
			waDBPath = defaultDB
		}
	}
	if waDBPath != "" {
		waChan := channel.NewWhatsAppChannel(waDBPath, cfg.Channels.WhatsApp.AllowedSenders)
		chanMgr.Register(waChan)
		slog.Info("whatsapp channel registered")
	}

	// Register send_message tool with channel manager as the sender
	tools.RegisterSendMessage(toolReg, chanMgr)

	// Register ask_agent tool for inter-agent delegation
	agentRunner := gateway.NewAgentRunner(providers, cfg, sessionStore)
	agentRunner.SetSender(chanMgr)
	agentRunner.SetSkills(skillLoader)
	agentRunner.SetMemory(memMgr)
	agentRunner.SetCortex(cx)
	tools.RegisterAskAgent(toolReg, agentRunner)

	// Config hot-reload
	var configWatcher *config.Watcher
	if cfg.Path() != "" {
		watcher, err := config.NewWatcher(cfg.Path(), func(newCfg *config.Config) {
			wsHandler.UpdateConfig(newCfg)
			slog.Info("config hot-reloaded")
		})
		if err == nil {
			watcher.Start()
			configWatcher = watcher
		} else {
			slog.Warn("config watcher not started", "error", err)
		}
	}

	// Start channel manager
	ctx, cancelRoot := context.WithCancel(context.Background())
	if err := chanMgr.Start(ctx); err != nil {
		cancelRoot()
		mcpTools.Close()
		return nil, fmt.Errorf("start channel manager: %w", err)
	}

	selfMonitor := monitor.New(remoteStore, chanMgr, func() channel.ChannelStatus {
		return chanMgr.ChannelStatus("telegram")
	}, len(providers))
	chanMgr.SetHealthReporter(selfMonitor)
	selfMonitor.Start(ctx)

	// Start heartbeat daemon for each agent if enabled
	var heartbeats []*heartbeat.Daemon
	if cfg.Heartbeat.Enabled {
		interval, err := time.ParseDuration(cfg.Heartbeat.Interval)
		if err != nil {
			interval = 30 * time.Minute
		}

		for _, agentCfg := range cfg.Agents.List {
			providerName, modelName := llm.ParseProviderModel(agentCfg.Model)
			provider, ok := providers[providerName]
			if !ok {
				continue
			}

			agentWorkspace := agentCfg.Workspace
			agentID := agentCfg.ID
			agentMaxTurns := agentCfg.MaxTurns

			agentSystemPrompt := agentCfg.SystemPrompt
			agentName := agentCfg.Name
			agentFn := func(ctx context.Context, prompt string) (string, error) {
				sess := session.NewSession(agentID, "heartbeat")
				hbToolReg := tools.NewRegistry()
				tools.RegisterCoreTools(hbToolReg, agentWorkspace, execPolicy)
				mcpTools.Register(hbToolReg)
				tools.RegisterSendMessage(hbToolReg, chanMgr)

				rt := &agent.Runtime{
					LLM:          provider,
					Tools:        hbToolReg,
					Session:      sess,
					AgentID:      agentID,
					AgentName:    agentName,
					Model:        modelName,
					Workspace:    agentWorkspace,
					MaxTurns:     agentMaxTurns,
					SystemPrompt: agentSystemPrompt,
					Skills:       skillLoader,
					Memory:       memMgr,
					Cortex:       cx,
				}
				return rt.RunSync(ctx, prompt, nil)
			}

			daemon := heartbeat.NewDaemon(agentCfg.Workspace, interval, agentFn)
			daemon.Start(ctx)
			heartbeats = append(heartbeats, daemon)
		}
	}

	// Start cron scheduler for agents with cron jobs
	cronScheduler := cron.NewScheduler()
	for _, agentCfg := range cfg.Agents.List {
		for _, cronJob := range agentCfg.Cron {
			providerName, modelName := llm.ParseProviderModel(agentCfg.Model)
			provider, ok := providers[providerName]
			if !ok {
				continue
			}
			agentWorkspace := agentCfg.Workspace
			agentID := agentCfg.ID
			agentMaxTurns := agentCfg.MaxTurns
			jobPrompt := cronJob.Prompt

			agentSystemPrompt := agentCfg.SystemPrompt
			agentName := agentCfg.Name
			agentFn := func(ctx context.Context, prompt string) (string, error) {
				sess := session.NewSession(agentID, "cron_"+cronJob.Name)
				cronToolReg := tools.NewRegistry()
				tools.RegisterCoreTools(cronToolReg, agentWorkspace, execPolicy)
				mcpTools.Register(cronToolReg)
				tools.RegisterSendMessage(cronToolReg, chanMgr)
				rt := &agent.Runtime{
					LLM:          provider,
					Tools:        cronToolReg,
					Session:      sess,
					AgentID:      agentID,
					AgentName:    agentName,
					Model:        modelName,
					Workspace:    agentWorkspace,
					MaxTurns:     agentMaxTurns,
					SystemPrompt: agentSystemPrompt,
					Skills:       skillLoader,
					Memory:       memMgr,
					Cortex:       cx,
				}
				return rt.RunSync(ctx, prompt, nil)
			}

			cronScheduler.Add(cron.Job{
				Name:     cronJob.Name,
				Schedule: cronJob.Schedule,
				Prompt:   jobPrompt,
				AgentFn:  agentFn,
				OutputFn: cronNotifyOutput(chanMgr),
			})
		}
	}

	cronAdapter := &CronSchedulerAdapter{
		Scheduler: cronScheduler,
		Ctx:       ctx,
		OutputFn:  cronNotifyOutput(chanMgr),
		StorePath: filepath.Join(dataDir, "cron-jobs.json"),
		RemoteStore: remoteStore,
		AgentFactory: func(jobName string) func(context.Context, string) (string, error) {
			return func(ctx context.Context, prompt string) (string, error) {
				defaultCfg := cfg.Agents.List[0]
				pName, mName := llm.ParseProviderModel(defaultCfg.Model)
				p, ok := providers[pName]
				if !ok {
					return "", fmt.Errorf("provider %q not available", pName)
				}
				cronSess := session.NewSession(defaultCfg.ID, "cron_"+jobName)
				cronToolReg := tools.NewRegistry()
				tools.RegisterCoreTools(cronToolReg, defaultCfg.Workspace, execPolicy)
				mcpTools.Register(cronToolReg)
				tools.RegisterSendMessage(cronToolReg, chanMgr)
				rt := &agent.Runtime{
					LLM:          p,
					Tools:        cronToolReg,
					Session:      cronSess,
					AgentID:      defaultCfg.ID,
					AgentName:    defaultCfg.Name,
					Model:        mName,
					Workspace:    defaultCfg.Workspace,
					MaxTurns:     defaultCfg.MaxTurns,
					SystemPrompt: defaultCfg.SystemPrompt,
					Skills:       skillLoader,
					Memory:       memMgr,
					Cortex:       cx,
				}
				return rt.RunSync(ctx, prompt, nil)
			}
		},
	}
	if err := cronAdapter.LoadPersisted(); err != nil {
		slog.Warn("could not restore persisted cron jobs", "error", err)
	}
	tools.RegisterCron(toolReg, cronAdapter)
	wsHandler.SetJobScheduler(cronAdapter)
	chanMgr.SetJobScheduler(cronAdapter)

	if len(cronScheduler.Jobs()) > 0 {
		cronScheduler.Start(ctx)
	}

	// Back up long-term memory immediately when available, then every five minutes.
	// Never upload an empty snapshot: a transient restore/read failure must not
	// replace a valid cloud backup with an empty one.
	var memoryBackupCancel context.CancelFunc
	if memMgr != nil && remoteStore != nil {
		backupCtx, cancelBackup := context.WithCancel(ctx)
		memoryBackupCancel = cancelBackup
		backupMemory := func() {
			entries := memMgr.Entries()
			if len(entries) == 0 {
				slog.Info("skipping empty memory backup; existing cloud snapshot preserved")
				return
			}
			snapshot := make([]persistence.MemoryEntry, 0, len(entries))
			for _, entry := range entries {
				snapshot = append(snapshot, persistence.MemoryEntry{ID:entry.ID, Title:entry.Title, Content:entry.Content, ModTime:entry.ModTime})
			}
			if err := remoteStore.SaveMemoryBackup(snapshot); err != nil {
				slog.Warn("memory backup to Supabase failed", "error", err, "entries", len(snapshot))
			} else {
				slog.Info("memory backup to Supabase completed", "entries", len(snapshot))
			}
		}
		backupMemory()
		go func() {
			ticker := time.NewTicker(5 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-backupCtx.Done(): return
				case <-ticker.C: backupMemory()
				}
			}
		}()
	}

	// Init metrics
	metrics := gateway.NewMetrics()

	// Start gateway HTTP server
	port := cfg.Gateway.Port
	srv := gateway.NewServer(cfg.Gateway.Host, port, wsHandler, gateway.ServerOptions{
		AuthToken:      cfg.Gateway.Auth.Token,
		MetricsHandler: metrics.Handler(),
		UIHandler:      gateway.NewUIHandler(cfg, version),
		ChatHandler:    gateway.NewChatHandler(port),
		JobsHandler:    gateway.NewJobsHandler(port),
		Settings: gateway.NewSettingsHandlers(cfg, func(newCfg *config.Config) {
			wsHandler.UpdateConfig(newCfg)
			slog.Info("config updated via settings page")
		}),
		LogBuffer:      logBuf,
	})

	cleanup := func() {
		if memoryBackupCancel != nil { memoryBackupCancel() }
		cancelRoot()
		mcpTools.Close()
		cronScheduler.Stop()
		for _, hb := range heartbeats {
			hb.Stop()
		}
		chanMgr.Stop()
		if configWatcher != nil {
			configWatcher.Stop()
		}
		if cx != nil {
			cx.Close()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx)
	}

	return &Result{
		Server:  srv,
		Config:  cfg,
		Cleanup: cleanup,
	}, nil
}
