package gateway

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nicolasramos/odooclaw/cmd/odooclaw/internal"
	"github.com/nicolasramos/odooclaw/pkg/agent"
	"github.com/nicolasramos/odooclaw/pkg/bus"
	"github.com/nicolasramos/odooclaw/pkg/channels"
	"github.com/nicolasramos/odooclaw/pkg/channels/app"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/dingtalk"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/discord"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/feishu"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/line"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/maixcam"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/odoo"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/onebot"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/pico"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/qq"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/slack"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/telegram"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/wecom"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/whatsapp"
	_ "github.com/nicolasramos/odooclaw/pkg/channels/whatsapp_native"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/cron"
	"github.com/nicolasramos/odooclaw/pkg/devices"
	"github.com/nicolasramos/odooclaw/pkg/health"
	"github.com/nicolasramos/odooclaw/pkg/heartbeat"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	"github.com/nicolasramos/odooclaw/pkg/media"
	"github.com/nicolasramos/odooclaw/pkg/pipeline"
	"github.com/nicolasramos/odooclaw/pkg/proactive"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/state"
	"github.com/nicolasramos/odooclaw/pkg/tools"
)

func gatewayCmd(debug bool) error {
	if debug {
		logger.SetLevel(logger.DEBUG)
		fmt.Println("🔍 Debug mode enabled")
	}

	cfg, err := internal.LoadConfig()
	if err != nil {
		return fmt.Errorf("error loading config: %w", err)
	}

	provider, modelID, err := providers.CreateProvider(cfg)
	if err != nil {
		return fmt.Errorf("error creating provider: %w", err)
	}

	// Use the resolved model ID from provider creation
	if modelID != "" {
		cfg.Agents.Defaults.ModelName = modelID
	}

	msgBus := bus.NewMessageBus()
	agentLoop := agent.NewAgentLoop(cfg, msgBus, provider)

	// Print agent startup info
	fmt.Println("\n📦 Agent Status:")
	startupInfo := agentLoop.GetStartupInfo()
	toolsInfo := startupInfo["tools"].(map[string]any)
	skillsInfo := startupInfo["skills"].(map[string]any)
	fmt.Printf("  • Tools: %d loaded\n", toolsInfo["count"])
	fmt.Printf("  • Skills: %d/%d available\n",
		skillsInfo["available"],
		skillsInfo["total"])

	// Log to file as well
	logger.InfoCF("agent", "Agent initialized",
		map[string]any{
			"tools_count":      toolsInfo["count"],
			"skills_total":     skillsInfo["total"],
			"skills_available": skillsInfo["available"],
		})

	// Setup cron tool and service
	execTimeout := time.Duration(cfg.Tools.Cron.ExecTimeoutMinutes) * time.Minute
	cronService := setupCronTool(
		agentLoop,
		msgBus,
		cfg.WorkspacePath(),
		cfg.Agents.Defaults.RestrictToWorkspace,
		execTimeout,
		cfg,
	)

	heartbeatService := heartbeat.NewHeartbeatService(
		cfg.WorkspacePath(),
		cfg.Heartbeat.Interval,
		cfg.Heartbeat.Enabled,
	)
	heartbeatService.SetBus(msgBus)
	heartbeatService.SetHandler(func(prompt, channel, chatID string) *tools.ToolResult {
		// Use cli:direct as fallback if no valid channel
		if channel == "" || chatID == "" {
			channel, chatID = "cli", "direct"
		}
		// Use ProcessHeartbeat - no session history, each heartbeat is independent
		var response string
		response, err = agentLoop.ProcessHeartbeat(context.Background(), prompt, channel, chatID)
		if err != nil {
			return tools.ErrorResult(fmt.Sprintf("Heartbeat error: %v", err))
		}
		if response == "HEARTBEAT_OK" {
			return tools.SilentResult("Heartbeat OK")
		}
		// For heartbeat, always return silent - the subagent result will be
		// sent to user via processSystemMessage when the async task completes
		return tools.SilentResult(response)
	})

	// Create media store for file lifecycle management with TTL cleanup
	mediaStore := media.NewFileMediaStoreWithCleanup(media.MediaCleanerConfig{
		Enabled:  cfg.Tools.MediaCleanup.Enabled,
		MaxAge:   time.Duration(cfg.Tools.MediaCleanup.MaxAge) * time.Minute,
		Interval: time.Duration(cfg.Tools.MediaCleanup.Interval) * time.Minute,
	})
	mediaStore.Start()

	channelManager, err := channels.NewManager(cfg, msgBus, mediaStore)
	if err != nil {
		mediaStore.Stop()
		return fmt.Errorf("error creating channel manager: %w", err)
	}

	// Wire the /system endpoint for module sync events. It uses the same
	// X-OdooClaw-Token contract as the Odoo channel webhook, and reloads the
	// MCP tool validator on modules_changed events.
	systemHandler := channels.NewSystemHandler(
		cfg.WorkspacePath(),
		cfg.Channels.Odoo.WebhookToken,
		func() error {
			if m := agentLoop.GetMCPManager(); m != nil {
				return m.ReloadValidatorFromTools()
			}
			return nil
		},
	)
	channelManager.SetSystemHandler(systemHandler)

	// Wire the proactive engine so Odoo can ask "the user just opened this
	// screen; would you say something?". The engine is stateless per request and
	// holds no LLM: it counts (Odoo does the counting) and applies the policy.
	// Delivery is NOT done here — Odoo posts the message itself, inside the
	// request scope of the user who triggered it (see pkg/proactive.Handler).
	var proactiveHandler http.Handler
	if cfg.Channels.Odoo.Proactive.Enabled {
		// Resolve the store path here rather than in config: the default depends
		// on the workspace, which is only known once the config is loaded. A
		// relative path is placed next to the rest of the agent state so it lands
		// on the same persistent volume; a restart must not lose the fact that a
		// user was already invited.
		storePath := cfg.Channels.Odoo.Proactive.StorePath
		if storePath == "" {
			storePath = filepath.Join(cfg.WorkspacePath(), "proactive.db")
		} else if !filepath.IsAbs(storePath) {
			storePath = filepath.Join(cfg.WorkspacePath(), storePath)
		}
		proactiveStore, err := proactive.NewSQLiteStore(storePath)
		if err != nil {
			logger.WarnCF("proactive", "Proactive engine disabled: store unavailable", map[string]any{
				"error": err.Error(),
				"path":  storePath,
			})
		} else {
			// Quiet hours are policy, not a constant: an operator in another
			// timezone, or a test at 22:00, must be able to move them.
			policy := proactive.DefaultPolicy()
			if raw := strings.TrimSpace(os.Getenv("ODOOCLAW_PROACTIVE_QUIET_FROM")); raw != "" {
				if hour, convErr := strconv.Atoi(raw); convErr == nil && hour >= 0 && hour <= 23 {
					policy.QuietFromHour = hour
				}
			}
			if raw := strings.TrimSpace(os.Getenv("ODOOCLAW_PROACTIVE_QUIET_TO")); raw != "" {
				if hour, convErr := strconv.Atoi(raw); convErr == nil && hour >= 0 && hour <= 23 {
					policy.QuietToHour = hour
				}
			}
			engine := proactive.NewEngine(
				proactive.DefaultPlaybooks(),
				policy,
				proactiveStore,
			)
			proactiveHandler = proactive.NewHandler(
				proactive.NewService(engine, nil, nil),
				cfg.Channels.Odoo.WebhookToken,
				true,
			)
			logger.InfoCF("proactive", "Proactive engine enabled", map[string]any{
				"path":      proactive.SignalPath,
				"playbooks": len(engine.Playbooks()),
			})
		}
	}

	// Wire the operational pipeline: a customer comment becomes a job. The
	// queue runs one job at a time, highest priority first, and its handler is
	// mounted under the same /odooclaw/ subtree as the proactive routes.
	if cfg.Channels.Odoo.Pipeline.Enabled {
		timeout := 2 * time.Minute
		if cfg.Channels.Odoo.Pipeline.TimeoutSeconds > 0 {
			timeout = time.Duration(cfg.Channels.Odoo.Pipeline.TimeoutSeconds) * time.Second
		}
		finishURL := cfg.Channels.Odoo.Pipeline.FinishURL
		if finishURL == "" {
			if base := os.Getenv("ODOO_URL"); base != "" {
				finishURL = strings.TrimRight(base, "/") + "/odooclaw/pipeline/finish"
			}
		}
		var processor pipeline.Processor
		if finishURL != "" {
			// The same agent that answers in the chat, so there is one brain and
			// not a second one with its own prompts.
			agentProcessor := pipeline.NewAgentProcessor(agentLoop, &pipeline.HTTPFinisher{
				URL:   finishURL,
				Token: cfg.Channels.Odoo.WebhookToken,
			})
			if mm := cfg.Channels.Odoo.Pipeline.Multimodal; mm.Enabled && mm.APIBase != "" && mm.Model != "" {
				mmTimeout := 60 * time.Second
				if mm.TimeoutSeconds > 0 {
					mmTimeout = time.Duration(mm.TimeoutSeconds) * time.Second
				}
				agentProcessor.WithAttachments(pipeline.NewOmniClient(mm.APIBase, mm.APIKey, mm.Model, mmTimeout))
			}
			processor = agentProcessor
		}
		queue := pipeline.NewQueue(processor, pipeline.Options{Timeout: timeout})
		jobHandler := pipeline.NewHandler(queue, cfg.Channels.Odoo.WebhookToken)
		var mounted http.Handler = jobHandler
		if proactiveHandler != nil {
			mounted = pipeline.Router(proactiveHandler, jobHandler)
		}
		channelManager.SetProactiveHandler("/odooclaw/", mounted)
		logger.InfoCF("pipeline", "Pipeline queue enabled", map[string]any{
			"path":    "/odooclaw/job",
			"timeout": timeout.String(),
		})
	} else if proactiveHandler != nil {
		// Proactive only: the whole subtree is the proactive handler.
		channelManager.SetProactiveHandler("/odooclaw/", proactiveHandler)
	}

	// Inject channel manager and media store into agent loop
	agentLoop.SetChannelManager(channelManager)
	agentLoop.SetMediaStore(mediaStore)

	// Mount the mobile-client channel (NRA-6107) when configured. Default-deny:
	// it is only registered when enabled AND a token secret is set AND a public
	// URL is known; otherwise the reason is logged and nothing is mounted.
	if err := mountAppChannel(channelManager, agentLoop, cronService, msgBus, cfg); err != nil {
		logger.WarnCF("channels.app", "App channel not mounted", map[string]any{
			"error": err.Error(),
		})
		fmt.Printf("⚠ App channel not mounted: %v\n", err)
	}

	enabledChannels := channelManager.GetEnabledChannels()
	if len(enabledChannels) > 0 {
		fmt.Printf("✓ Channels enabled: %s\n", enabledChannels)
	} else {
		fmt.Println("⚠ Warning: No channels enabled")
	}

	fmt.Printf("✓ Gateway started on %s:%d\n", cfg.Gateway.Host, cfg.Gateway.Port)
	fmt.Println("Press Ctrl+C to stop")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := cronService.Start(); err != nil {
		fmt.Printf("Error starting cron service: %v\n", err)
	}
	fmt.Println("✓ Cron service started")

	if err := heartbeatService.Start(); err != nil {
		fmt.Printf("Error starting heartbeat service: %v\n", err)
	}
	if cfg.Heartbeat.Enabled {
		fmt.Println("✓ Heartbeat service started")
	} else {
		fmt.Println("✓ Heartbeat service disabled")
	}

	stateManager := state.NewManager(cfg.WorkspacePath())
	deviceService := devices.NewService(devices.Config{
		Enabled:    cfg.Devices.Enabled,
		MonitorUSB: cfg.Devices.MonitorUSB,
	}, stateManager)
	deviceService.SetBus(msgBus)
	if err := deviceService.Start(ctx); err != nil {
		fmt.Printf("Error starting device service: %v\n", err)
	} else if cfg.Devices.Enabled {
		fmt.Println("✓ Device event service started")
	}

	// Setup shared HTTP server with health endpoints and webhook handlers
	healthServer := health.NewServer(cfg.Gateway.Host, cfg.Gateway.Port)
	addr := fmt.Sprintf("%s:%d", cfg.Gateway.Host, cfg.Gateway.Port)
	channelManager.SetupHTTPServer(addr, healthServer)
	if err := channelManager.SetupHTTPServerTLS(
		cfg.Gateway.TLS.Enabled,
		cfg.Gateway.TLS.CertFile,
		cfg.Gateway.TLS.KeyFile,
	); err != nil {
		return err
	}

	if err := channelManager.StartAll(ctx); err != nil {
		fmt.Printf("Error starting channels: %v\n", err)
		return err
	}

	scheme := "http"
	if cfg.Gateway.TLS.Enabled {
		scheme = "https"
	}
	fmt.Printf("✓ Health endpoints available at %s://%s:%d/health and /ready\n", scheme, cfg.Gateway.Host, cfg.Gateway.Port)

	go agentLoop.Run(ctx)

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt)
	<-sigChan

	fmt.Println("\nShutting down...")
	if cp, ok := provider.(providers.StatefulProvider); ok {
		cp.Close()
	}
	cancel()
	msgBus.Close()

	// Use a fresh context with timeout for graceful shutdown,
	// since the original ctx is already canceled.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	channelManager.StopAll(shutdownCtx)
	deviceService.Stop()
	heartbeatService.Stop()
	cronService.Stop()
	mediaStore.Stop()
	agentLoop.Stop()
	fmt.Println("✓ Gateway stopped")

	return nil
}

func setupCronTool(
	agentLoop *agent.AgentLoop,
	msgBus *bus.MessageBus,
	workspace string,
	restrict bool,
	execTimeout time.Duration,
	cfg *config.Config,
) *cron.CronService {
	cronStorePath := filepath.Join(workspace, "cron", "jobs.json")

	// Create cron service
	cronService := cron.NewCronService(cronStorePath, nil)

	// Create and register CronTool
	cronTool, err := tools.NewCronTool(cronService, agentLoop, msgBus, workspace, restrict, execTimeout, cfg)
	if err != nil {
		log.Fatalf("Critical error during CronTool initialization: %v", err)
	}

	agentLoop.RegisterTool(cronTool)

	// Artifacts: the assistant can keep what it made. The endpoint lives in
	// Odoo; with no ODOO_URL the tool answers with a clear error instead of
	// pretending it saved anything.
	agentLoop.RegisterTool(tools.NewArtifactCreateTool(os.Getenv("ODOO_URL"), cfg.Channels.Odoo.WebhookToken))
	// Knowledge: answer from the OCA document pages and cite them.
	agentLoop.RegisterTool(tools.NewKnowledgeSearchTool(os.Getenv("ODOO_URL"), cfg.Channels.Odoo.WebhookToken))

	// Set the onJob handler
	cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
		result := cronTool.ExecuteJob(context.Background(), job)
		return result, nil
	})

	return cronService
}

// appInsecureHTTPWarning returns the loud startup warning when the app
// channel runs with allow_insecure_http=true on a NON-localhost public URL
// (NRA-6107 security triage): the tokens then travel in clear text and
// anyone on the network can capture them. Returns "" when there is nothing
// to warn about — https, localhost/127.0.0.1 (the documented dev case), or
// the flag off (the mount rejects a non-localhost http URL before this
// matters, so the error path owns that case).
//
// Pure function: the decision is testable without booting the gateway.
func appInsecureHTTPWarning(publicURL string, allowInsecure bool) string {
	if !allowInsecure || !strings.HasPrefix(publicURL, "http://") {
		return ""
	}
	rest := strings.TrimPrefix(publicURL, "http://")
	host := strings.SplitN(rest, "/", 2)[0]
	// Strip the port: "localhost:18069" is the dev case, not a remote host.
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "localhost" || host == "127.0.0.1" {
		return ""
	}
	return "INSECURE: app channel running with plain HTTP on a non-localhost public URL (" +
		publicURL + "); app tokens travel in clear text and can be captured on the network. " +
		"Set channels.app.allow_insecure_http=false and serve TLS in production."
}

// mountAppChannel builds the mobile-client channel (NRA-6107) and registers
// it on the channel manager. It is default-deny: the channel is only mounted
// when enabled AND a token secret of at least 32 bytes is set AND a public
// URL is known. An http:// public URL is only accepted with
// allow_insecure_http or a localhost host, and logs a WARN. Returns an
// error (which the caller logs) when the channel must not be mounted.
func mountAppChannel(
	channelManager *channels.Manager,
	agentLoop *agent.AgentLoop,
	cronService *cron.CronService,
	msgBus *bus.MessageBus,
	cfg *config.Config,
) error {
	appCfg := cfg.Channels.App
	if !appCfg.Enabled {
		return nil // not enabled: nothing to do, not an error
	}
	if len(appCfg.TokenSecret) < 32 {
		return fmt.Errorf("channels.app.enabled but token_secret is missing or shorter than 32 bytes")
	}
	publicURL := strings.TrimSuffix(strings.TrimSpace(appCfg.PublicURL), "/")
	if publicURL == "" {
		return fmt.Errorf("channels.app.enabled but public_url is empty")
	}
	if !strings.HasPrefix(publicURL, "https://") {
		if !strings.HasPrefix(publicURL, "http://") {
			return fmt.Errorf("channels.app.public_url must be an absolute http(s) URL")
		}
		rest := strings.TrimPrefix(publicURL, "http://")
		host := strings.SplitN(rest, "/", 2)[0]
		if host != "localhost" && host != "127.0.0.1" && !appCfg.AllowInsecureHTTP {
			return fmt.Errorf("channels.app.public_url is http and not localhost; set allow_insecure_http to accept it")
		}
		// Loud warning (NRA-6107 security triage): plain HTTP on a
		// non-localhost URL with allow_insecure_http=true means the app
		// tokens travel in clear text and anyone on the network can capture
		// them. The mount is NOT blocked (.21 verification keeps working),
		// but the warning must be impossible to miss: console + structured
		// log, every startup.
		if warning := appInsecureHTTPWarning(publicURL, appCfg.AllowInsecureHTTP); warning != "" {
			logger.WarnCF("channels.app", warning, map[string]any{
				"public_url": publicURL,
				"host":       host,
			})
		} else {
			logger.WarnCF("channels.app", "App channel public_url is plain http", map[string]any{
				"public_url": publicURL,
			})
		}
	}

	reader := agent.NewSessionReader(agentLoop)
	odooURL := os.Getenv("ODOO_URL")
	ch := app.New(appCfg, msgBus, reader, cronService, odooURL, cfg.Channels.Odoo.WebhookToken)
	channelManager.RegisterChannel("app", ch)
	logger.InfoCF("channels.app", "App channel mounted", map[string]any{
		"path":       ch.WebhookPath(),
		"public_url": publicURL,
	})
	return nil
}
