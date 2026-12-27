package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"github.com/caarlos0/env/v11"

	"github.com/nicolasramos/odooclaw/pkg/fileutil"
)

// rrCounter is a global counter for round-robin load balancing across models.
var rrCounter atomic.Uint64

// FlexibleStringSlice is a []string that also accepts JSON numbers,
// so allow_from can contain both "123" and 123.
type FlexibleStringSlice []string

func (f *FlexibleStringSlice) UnmarshalJSON(data []byte) error {
	// Try []string first
	var ss []string
	if err := json.Unmarshal(data, &ss); err == nil {
		*f = ss
		return nil
	}

	// Try []interface{} to handle mixed types
	var raw []any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	result := make([]string, 0, len(raw))
	for _, v := range raw {
		switch val := v.(type) {
		case string:
			result = append(result, val)
		case float64:
			result = append(result, fmt.Sprintf("%.0f", val))
		default:
			result = append(result, fmt.Sprintf("%v", val))
		}
	}
	*f = result
	return nil
}

type Config struct {
	Agents     AgentsConfig     `json:"agents"`
	Bindings   []AgentBinding   `json:"bindings,omitempty"`
	Session    SessionConfig    `json:"session,omitempty"`
	Engram     EngramConfig     `json:"engram,omitempty"`
	Channels   ChannelsConfig   `json:"channels"`
	Providers  ProvidersConfig  `json:"providers,omitempty"`
	ModelList  []ModelConfig    `json:"model_list"` // New model-centric provider configuration
	Gateway    GatewayConfig    `json:"gateway"`
	Tools      ToolsConfig      `json:"tools"`
	Heartbeat  HeartbeatConfig  `json:"heartbeat"`
	Devices    DevicesConfig    `json:"devices"`
	Multimodel MultimodelConfig `json:"multimodel,omitempty"`
	Voice      VoiceConfig      `json:"voice,omitempty"`
}

// VoiceConfig configures speech input and output. Both sides are
// OpenAI-compatible endpoints, so any server implementing
// /v1/audio/transcriptions or /v1/audio/speech works without code changes:
// Phonon, faster-whisper's server, Qwen3-TTS, Piper or a cloud API.
type VoiceConfig struct {
	STT  STTConfig       `json:"stt,omitempty"`
	TTS  TTSConfig       `json:"tts,omitempty"`
	Call VoiceCallConfig `json:"call,omitempty"`
}

// VoiceCallConfig configures the real-time voice call channel (NRA-6794 F1):
// an inbound telephone channel (Twilio Media Streams over WebSocket) that
// transcribes each caller turn, runs the regular agent with its tools and
// gates, and synthesizes the response back as audio.
//
// Security defaults are fail-closed: an empty AllowList denies every caller
// (voice is public ingress — the opposite of chat channels), and webhooks
// without a valid operator signature are rejected.
type VoiceCallConfig struct {
	Enabled  bool   `json:"enabled"                env:"ODOOCLAW_VOICE_CALL_ENABLED"`
	Provider string `json:"provider,omitempty"` // "twilio" (F1); other operators are adapters
	// AuthToken is the operator webhook signing secret (Twilio auth token).
	// It also signs the ephemeral WebSocket stream tokens. Required.
	AuthToken string `json:"auth_token,omitempty" env:"ODOOCLAW_VOICE_CALL_AUTH_TOKEN"`
	// PublicBaseURL is the public origin of this gateway (e.g.
	// https://bot.example.com). Used to build the signature base URL and the
	// wss:// stream URL returned in TwiML. When empty, derived from the
	// request (X-Forwarded-Proto + Host).
	PublicBaseURL string `json:"public_base_url,omitempty"`

	// AgentID pins the agent that answers calls; its session keys become
	// "agent:<AgentID>:voice:<callID>" (one session per call). When empty the
	// router builds a per-call peer session for the default agent.
	AgentID string `json:"agent_id,omitempty"`
	// OdooUserID is the dedicated low-privilege Odoo user that voice tool
	// calls run as (spec D4). Caller ID is UX and allowlist input only —
	// never authentication.
	OdooUserID string `json:"odoo_user_id,omitempty"`

	// AllowList holds caller numbers (E.164-ish). EMPTY DENIES EVERYONE.
	AllowList []string `json:"allow_list,omitempty"`

	Language string `json:"language,omitempty"` // default "es"

	// Caller-facing prompts (Spanish by default; configurable per deployment).
	Greeting         string `json:"greeting,omitempty"`
	Farewell         string `json:"farewell,omitempty"`
	HoldPrompt       string `json:"hold_prompt,omitempty"`
	BusyPrompt       string `json:"busy_prompt,omitempty"`
	NotAllowedPrompt string `json:"not_allowed_prompt,omitempty"`
	DurationWarning  string `json:"duration_warning,omitempty"`
	CostWarning      string `json:"cost_warning,omitempty"`
	ToolLimitPrompt  string `json:"tool_limit_prompt,omitempty"`
	VoiceErrorPrompt string `json:"voice_error_prompt,omitempty"`

	// Voice selection (spec D3): Voices maps "<agent>:<lang>" or "<lang>" to
	// a voice name; Voice is the channel default; the built-in fallback is
	// "Alba" (phonon-40m, es).
	Voice  string            `json:"voice,omitempty"`
	Voices map[string]string `json:"voices,omitempty"`

	// Per-call limits (spec D4).
	MaxDurationSeconds     int     `json:"max_duration_seconds,omitempty"`      // default 600
	MaxToolCalls           int     `json:"max_tool_calls,omitempty"`            // default 20
	MaxConcurrentCalls     int     `json:"max_concurrent_calls,omitempty"`      // default 2
	SilenceTimeoutSeconds  int     `json:"silence_timeout_seconds,omitempty"`   // default 15
	HoldPromptAfterSeconds int     `json:"hold_prompt_after_seconds,omitempty"` // default 2
	MaxCostUSD             float64 `json:"max_cost_usd,omitempty"`              // 0 = unlimited
	// CostPerMinuteUSD feeds the per-call cost estimate (operator minutes;
	// spec D3 Twilio inbound + media streams ≈ 0.0129).
	CostPerMinuteUSD float64 `json:"cost_per_minute_usd,omitempty"` // default 0.0129

	// Metrics (spec D2): /voice/metrics serves the p50/p95 report when
	// MetricsToken is set; empty disables the route. MetricsKeep bounds the
	// in-memory ring (default 100).
	MetricsToken string `json:"metrics_token,omitempty"`
	MetricsKeep  int    `json:"metrics_keep,omitempty"`

	// VAD / end-of-turn tuning (spec D2: configurable parameters).
	VadThreshold int `json:"vad_threshold,omitempty"`  // RMS on 16-bit scale; default 500
	MinSpeechMS  int `json:"min_speech_ms,omitempty"`  // default 400
	MinSilenceMS int `json:"min_silence_ms,omitempty"` // default 700
}

// STTConfig describes the speech-to-text endpoint. Provider is informational;
// an empty BaseURL disables transcription.
type STTConfig struct {
	Provider string `json:"provider,omitempty"` // phonon | whisper | openai | ""
	BaseURL  string `json:"base_url,omitempty"` // e.g. http://127.0.0.1:8010/v1
	Model    string `json:"model,omitempty"`    // e.g. phonon-2.5
	APIKey   string `json:"api_key,omitempty"`
	Language string `json:"language,omitempty"` // ISO code hint, e.g. es
}

// TTSConfig describes the speech output endpoint. An empty BaseURL disables
// speech synthesis.
type TTSConfig struct {
	Provider string `json:"provider,omitempty"` // local | edge | openai | ""
	BaseURL  string `json:"base_url,omitempty"` // e.g. http://127.0.0.1:8011/v1
	Model    string `json:"model,omitempty"`
	Voice    string `json:"voice,omitempty"` // e.g. sohee, es_es_f1
	APIKey   string `json:"api_key,omitempty"`
	Format   string `json:"format,omitempty"` // wav | mp3 | opus
}

// MarshalJSON implements custom JSON marshaling for Config
// to omit providers section when empty and session when empty
func (c Config) MarshalJSON() ([]byte, error) {
	type Alias Config
	aux := &struct {
		Providers *ProvidersConfig `json:"providers,omitempty"`
		Session   *SessionConfig   `json:"session,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(&c),
	}

	// Only include providers if not empty
	if !c.Providers.IsEmpty() {
		aux.Providers = &c.Providers
	}

	// Only include session if not empty
	if c.Session.DMScope != "" || len(c.Session.IdentityLinks) > 0 {
		aux.Session = &c.Session
	}

	return json.Marshal(aux)
}

type AgentsConfig struct {
	Defaults AgentDefaults `json:"defaults"`
	List     []AgentConfig `json:"list,omitempty"`
}

// AgentModelConfig supports both string and structured model config.
// String format: "gpt-4" (just primary, no fallbacks)
// Object format: {"primary": "gpt-4", "fallbacks": ["claude-haiku"]}
type AgentModelConfig struct {
	Primary   string   `json:"primary,omitempty"`
	Fallbacks []string `json:"fallbacks,omitempty"`
}

func (m *AgentModelConfig) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		m.Primary = s
		m.Fallbacks = nil
		return nil
	}
	type raw struct {
		Primary   string   `json:"primary"`
		Fallbacks []string `json:"fallbacks"`
	}
	var r raw
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	m.Primary = r.Primary
	m.Fallbacks = r.Fallbacks
	return nil
}

func (m AgentModelConfig) MarshalJSON() ([]byte, error) {
	if len(m.Fallbacks) == 0 && m.Primary != "" {
		return json.Marshal(m.Primary)
	}
	type raw struct {
		Primary   string   `json:"primary,omitempty"`
		Fallbacks []string `json:"fallbacks,omitempty"`
	}
	return json.Marshal(raw{Primary: m.Primary, Fallbacks: m.Fallbacks})
}

type AgentConfig struct {
	ID        string            `json:"id"`
	Default   bool              `json:"default,omitempty"`
	Name      string            `json:"name,omitempty"`
	Workspace string            `json:"workspace,omitempty"`
	Model     *AgentModelConfig `json:"model,omitempty"`
	Skills    []string          `json:"skills,omitempty"`
	Subagents *SubagentsConfig  `json:"subagents,omitempty"`
}

type SubagentsConfig struct {
	AllowAgents []string          `json:"allow_agents,omitempty"`
	Model       *AgentModelConfig `json:"model,omitempty"`
}

type PeerMatch struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type BindingMatch struct {
	Channel   string     `json:"channel"`
	AccountID string     `json:"account_id,omitempty"`
	Peer      *PeerMatch `json:"peer,omitempty"`
	GuildID   string     `json:"guild_id,omitempty"`
	TeamID    string     `json:"team_id,omitempty"`
}

type AgentBinding struct {
	AgentID string       `json:"agent_id"`
	Match   BindingMatch `json:"match"`
}

type SessionConfig struct {
	DMScope       string              `json:"dm_scope,omitempty"`
	IdentityLinks map[string][]string `json:"identity_links,omitempty"`
}

type EngramConfig struct {
	Enabled   bool   `json:"enabled" env:"ODOOCLAW_ENGRAM_ENABLED"`
	MCPServer string `json:"mcp_server" env:"ODOOCLAW_ENGRAM_MCP_SERVER"`
}

type AgentDefaults struct {
	Workspace                 string   `json:"workspace"                       env:"ODOOCLAW_AGENTS_DEFAULTS_WORKSPACE"`
	RestrictToWorkspace       bool     `json:"restrict_to_workspace"           env:"ODOOCLAW_AGENTS_DEFAULTS_RESTRICT_TO_WORKSPACE"`
	AllowReadOutsideWorkspace bool     `json:"allow_read_outside_workspace"    env:"ODOOCLAW_AGENTS_DEFAULTS_ALLOW_READ_OUTSIDE_WORKSPACE"`
	Provider                  string   `json:"provider"                        env:"ODOOCLAW_AGENTS_DEFAULTS_PROVIDER"`
	ModelName                 string   `json:"model_name,omitempty"            env:"ODOOCLAW_AGENTS_DEFAULTS_MODEL_NAME"`
	Model                     string   `json:"model"                           env:"ODOOCLAW_AGENTS_DEFAULTS_MODEL"` // Deprecated: use model_name instead
	ModelFallbacks            []string `json:"model_fallbacks,omitempty"`
	ImageModel                string   `json:"image_model,omitempty"           env:"ODOOCLAW_AGENTS_DEFAULTS_IMAGE_MODEL"`
	ImageModelFallbacks       []string `json:"image_model_fallbacks,omitempty"`
	MaxTokens                 int      `json:"max_tokens"                      env:"ODOOCLAW_AGENTS_DEFAULTS_MAX_TOKENS"`
	Temperature               *float64 `json:"temperature,omitempty"           env:"ODOOCLAW_AGENTS_DEFAULTS_TEMPERATURE"`
	MaxToolIterations         int      `json:"max_tool_iterations"             env:"ODOOCLAW_AGENTS_DEFAULTS_MAX_TOOL_ITERATIONS"`
	MaxMediaSize              int      `json:"max_media_size,omitempty"        env:"ODOOCLAW_AGENTS_DEFAULTS_MAX_MEDIA_SIZE"`
	// ContextWindowTokens limits history sent to the LLM per request.
	// Uses a 1 token ~4 chars heuristic. Oldest messages are dropped first,
	// always preserving tool_use/tool_result pairs. nil = unlimited.
	// Default: 800000 (80% of 1M, leaves room for system prompt and current message).
	ContextWindowTokens *int `json:"context_window_tokens,omitempty" env:"ODOOCLAW_AGENTS_DEFAULTS_CONTEXT_WINDOW_TOKENS"`
	// ToolResultMaxChars caps the content of each tool result stored in history.
	// Long results are truncated head+tail with a marker. nil = unlimited.
	// Default: 4000 (~1000 tokens). Tool calls returning 2MB+ are the #1 cause
	// of context overflow; capping them here prevents cascade failures.
	ToolResultMaxChars *int `json:"tool_result_max_chars,omitempty" env:"ODOOCLAW_AGENTS_DEFAULTS_TOOL_RESULT_MAX_CHARS"`
}

const DefaultMaxMediaSize = 20 * 1024 * 1024 // 20 MB

func (d *AgentDefaults) GetMaxMediaSize() int {
	if d.MaxMediaSize > 0 {
		return d.MaxMediaSize
	}
	return DefaultMaxMediaSize
}

// GetModelName returns the effective model name for the agent defaults.
// It prefers the new "model_name" field but falls back to "model" for backward compatibility.
func (d *AgentDefaults) GetModelName() string {
	if d.ModelName != "" {
		return d.ModelName
	}
	return d.Model
}

type OdooConfig struct {
	Enabled            bool                `json:"enabled"              env:"ODOOCLAW_CHANNELS_ODOO_ENABLED"`
	WebhookHost        string              `json:"webhook_host"         env:"ODOOCLAW_CHANNELS_ODOO_WEBHOOK_HOST"`
	WebhookPort        int                 `json:"webhook_port"         env:"ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PORT"`
	WebhookPath        string              `json:"webhook_path"         env:"ODOOCLAW_CHANNELS_ODOO_WEBHOOK_PATH"`
	TargetDB           string              `json:"target_db,omitempty"  env:"ODOOCLAW_CHANNELS_ODOO_TARGET_DB"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"           env:"ODOOCLAW_CHANNELS_ODOO_ALLOW_FROM"`
	AllowGroupMentions bool                `json:"allow_group_mentions" env:"ODOOCLAW_CHANNELS_ODOO_ALLOW_GROUP_MENTIONS"`
	WebhookToken       string              `json:"webhook_token"        env:"ODOOCLAW_CHANNELS_ODOO_WEBHOOK_TOKEN"`
	// WebhookAllowNoToken explicitly permits the webhook to run without a
	// configured WebhookToken (local development only). Default false: an
	// unconfigured token REJECTS every webhook request instead of silently
	// accepting anyone.
	WebhookAllowNoToken bool   `json:"webhook_allow_no_token" env:"ODOOCLAW_CHANNELS_ODOO_WEBHOOK_ALLOW_NO_TOKEN"`
	ReasoningChannelID  string `json:"reasoning_channel_id" env:"ODOOCLAW_CHANNELS_ODOO_REASONING_CHANNEL_ID"`
	// MaxJobsPerUser caps how many cron jobs one Odoo user can own through the
	// /odooclaw/cron/jobs API (NRA-6603 §3.2). Zero or negative falls back to
	// cron.DefaultMaxJobsPerUser (50).
	MaxJobsPerUser int `json:"max_jobs_per_user" env:"ODOOCLAW_CHANNELS_ODOO_MAX_JOBS_PER_USER"`
	// Proactive configures the assistance engine that answers Odoo's "the user
	// opened this screen; would you say something?". Off by default: an
	// assistant that starts talking before anyone asked for it should be an
	// explicit decision, not something a deploy switches on by accident.
	Proactive ProactiveConfig `json:"proactive"`
	// Pipeline configures the operational queue: a customer writes on a record
	// and the bot observes, drafts or answers according to the Odoo pipeline.
	// Off by default, like proactivity.
	Pipeline PipelineConfig `json:"pipeline"`
}

// PipelineConfig configures the operational pipeline queue.
type PipelineConfig struct {
	// Enabled mounts POST /odooclaw/job and starts the queue.
	Enabled bool `json:"enabled" env:"ODOOCLAW_ODOO_PIPELINE_ENABLED"`
	// TimeoutSeconds bounds one job. 0 uses the queue default (2 minutes).
	TimeoutSeconds int `json:"timeout_seconds" env:"ODOOCLAW_ODOO_PIPELINE_TIMEOUT_SECONDS"`
	// FinishURL is the Odoo endpoint that applies a run's outcome. Empty derives
	// it from ODOO_URL.
	FinishURL string `json:"finish_url" env:"ODOOCLAW_ODOO_PIPELINE_FINISH_URL"`
	// Multimodal reads pictures and voice notes before the agent answers.
	// Off by default: without a model, the job runs with the text it has.
	Multimodal MultimodalConfig `json:"multimodal"`
}

// MultimodalConfig points at an OpenAI-compatible model that accepts images
// and audio (the LFM3 Omni family does both through the same endpoint).
type MultimodalConfig struct {
	Enabled        bool   `json:"enabled" env:"ODOOCLAW_ODOO_PIPELINE_MULTIMODAL_ENABLED"`
	APIBase        string `json:"api_base" env:"ODOOCLAW_ODOO_PIPELINE_MULTIMODAL_API_BASE"`
	APIKey         string `json:"api_key" env:"ODOOCLAW_ODOO_PIPELINE_MULTIMODAL_API_KEY"`
	Model          string `json:"model" env:"ODOOCLAW_ODOO_PIPELINE_MULTIMODAL_MODEL"`
	TimeoutSeconds int    `json:"timeout_seconds" env:"ODOOCLAW_ODOO_PIPELINE_MULTIMODAL_TIMEOUT_SECONDS"`
}

// ProactiveConfig configures the proactive assistance engine.
type ProactiveConfig struct {
	// Enabled mounts the signal endpoint. When false the engine is not built at
	// all, so nothing is listening and nothing can be offered.
	Enabled bool `json:"enabled" env:"ODOOCLAW_ODOO_PROACTIVE_ENABLED"`
	// StorePath is the SQLite file holding the anti-nuisance state: who was
	// already invited, cooldowns, daily counts. It MUST be on persistent storage
	// — on a tmpfs a restart would re-invite every user, including those who
	// already declined.
	StorePath string `json:"store_path" env:"ODOOCLAW_ODOO_PROACTIVE_STORE_PATH"`
}

type ChannelsConfig struct {
	WhatsApp   WhatsAppConfig   `json:"whatsapp"`
	Telegram   TelegramConfig   `json:"telegram"`
	Feishu     FeishuConfig     `json:"feishu"`
	Discord    DiscordConfig    `json:"discord"`
	MaixCam    MaixCamConfig    `json:"maixcam"`
	QQ         QQConfig         `json:"qq"`
	DingTalk   DingTalkConfig   `json:"dingtalk"`
	Slack      SlackConfig      `json:"slack"`
	LINE       LINEConfig       `json:"line"`
	OneBot     OneBotConfig     `json:"onebot"`
	WeCom      WeComConfig      `json:"wecom"`
	WeComApp   WeComAppConfig   `json:"wecom_app"`
	WeComAIBot WeComAIBotConfig `json:"wecom_aibot"`
	Pico       PicoConfig       `json:"pico"`
	Odoo       OdooConfig       `json:"odoo"`
}

// GroupTriggerConfig controls when the bot responds in group chats.
type GroupTriggerConfig struct {
	MentionOnly bool     `json:"mention_only,omitempty"`
	Prefixes    []string `json:"prefixes,omitempty"`
}

// TypingConfig controls typing indicator behavior (Phase 10).
type TypingConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

// PlaceholderConfig controls placeholder message behavior (Phase 10).
type PlaceholderConfig struct {
	Enabled bool   `json:"enabled,omitempty"`
	Text    string `json:"text,omitempty"`
}

type WhatsAppConfig struct {
	Enabled            bool                `json:"enabled"              env:"ODOOCLAW_CHANNELS_WHATSAPP_ENABLED"`
	BridgeURL          string              `json:"bridge_url"           env:"ODOOCLAW_CHANNELS_WHATSAPP_BRIDGE_URL"`
	UseNative          bool                `json:"use_native"           env:"ODOOCLAW_CHANNELS_WHATSAPP_USE_NATIVE"`
	SessionStorePath   string              `json:"session_store_path"   env:"ODOOCLAW_CHANNELS_WHATSAPP_SESSION_STORE_PATH"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"           env:"ODOOCLAW_CHANNELS_WHATSAPP_ALLOW_FROM"`
	ReasoningChannelID string              `json:"reasoning_channel_id" env:"ODOOCLAW_CHANNELS_WHATSAPP_REASONING_CHANNEL_ID"`
}

type TelegramConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_TELEGRAM_ENABLED"`
	Token              string              `json:"token"                   env:"ODOOCLAW_CHANNELS_TELEGRAM_TOKEN"`
	BaseURL            string              `json:"base_url"                env:"ODOOCLAW_CHANNELS_TELEGRAM_BASE_URL"`
	Proxy              string              `json:"proxy"                   env:"ODOOCLAW_CHANNELS_TELEGRAM_PROXY"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_TELEGRAM_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	Typing             TypingConfig        `json:"typing,omitempty"`
	Placeholder        PlaceholderConfig   `json:"placeholder,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_TELEGRAM_REASONING_CHANNEL_ID"`
}

type FeishuConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_FEISHU_ENABLED"`
	AppID              string              `json:"app_id"                  env:"ODOOCLAW_CHANNELS_FEISHU_APP_ID"`
	AppSecret          string              `json:"app_secret"              env:"ODOOCLAW_CHANNELS_FEISHU_APP_SECRET"`
	EncryptKey         string              `json:"encrypt_key"             env:"ODOOCLAW_CHANNELS_FEISHU_ENCRYPT_KEY"`
	VerificationToken  string              `json:"verification_token"      env:"ODOOCLAW_CHANNELS_FEISHU_VERIFICATION_TOKEN"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_FEISHU_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	Placeholder        PlaceholderConfig   `json:"placeholder,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_FEISHU_REASONING_CHANNEL_ID"`
}

type DiscordConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_DISCORD_ENABLED"`
	Token              string              `json:"token"                   env:"ODOOCLAW_CHANNELS_DISCORD_TOKEN"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_DISCORD_ALLOW_FROM"`
	MentionOnly        bool                `json:"mention_only"            env:"ODOOCLAW_CHANNELS_DISCORD_MENTION_ONLY"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	Typing             TypingConfig        `json:"typing,omitempty"`
	Placeholder        PlaceholderConfig   `json:"placeholder,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_DISCORD_REASONING_CHANNEL_ID"`
}

type MaixCamConfig struct {
	Enabled            bool                `json:"enabled"              env:"ODOOCLAW_CHANNELS_MAIXCAM_ENABLED"`
	Host               string              `json:"host"                 env:"ODOOCLAW_CHANNELS_MAIXCAM_HOST"`
	Port               int                 `json:"port"                 env:"ODOOCLAW_CHANNELS_MAIXCAM_PORT"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"           env:"ODOOCLAW_CHANNELS_MAIXCAM_ALLOW_FROM"`
	ReasoningChannelID string              `json:"reasoning_channel_id" env:"ODOOCLAW_CHANNELS_MAIXCAM_REASONING_CHANNEL_ID"`
}

type QQConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_QQ_ENABLED"`
	AppID              string              `json:"app_id"                  env:"ODOOCLAW_CHANNELS_QQ_APP_ID"`
	AppSecret          string              `json:"app_secret"              env:"ODOOCLAW_CHANNELS_QQ_APP_SECRET"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_QQ_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_QQ_REASONING_CHANNEL_ID"`
}

type DingTalkConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_DINGTALK_ENABLED"`
	ClientID           string              `json:"client_id"               env:"ODOOCLAW_CHANNELS_DINGTALK_CLIENT_ID"`
	ClientSecret       string              `json:"client_secret"           env:"ODOOCLAW_CHANNELS_DINGTALK_CLIENT_SECRET"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_DINGTALK_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_DINGTALK_REASONING_CHANNEL_ID"`
}

type SlackConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_SLACK_ENABLED"`
	BotToken           string              `json:"bot_token"               env:"ODOOCLAW_CHANNELS_SLACK_BOT_TOKEN"`
	AppToken           string              `json:"app_token"               env:"ODOOCLAW_CHANNELS_SLACK_APP_TOKEN"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_SLACK_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	Typing             TypingConfig        `json:"typing,omitempty"`
	Placeholder        PlaceholderConfig   `json:"placeholder,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_SLACK_REASONING_CHANNEL_ID"`
}

type LINEConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_LINE_ENABLED"`
	ChannelSecret      string              `json:"channel_secret"          env:"ODOOCLAW_CHANNELS_LINE_CHANNEL_SECRET"`
	ChannelAccessToken string              `json:"channel_access_token"    env:"ODOOCLAW_CHANNELS_LINE_CHANNEL_ACCESS_TOKEN"`
	WebhookHost        string              `json:"webhook_host"            env:"ODOOCLAW_CHANNELS_LINE_WEBHOOK_HOST"`
	WebhookPort        int                 `json:"webhook_port"            env:"ODOOCLAW_CHANNELS_LINE_WEBHOOK_PORT"`
	WebhookPath        string              `json:"webhook_path"            env:"ODOOCLAW_CHANNELS_LINE_WEBHOOK_PATH"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_LINE_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	Typing             TypingConfig        `json:"typing,omitempty"`
	Placeholder        PlaceholderConfig   `json:"placeholder,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_LINE_REASONING_CHANNEL_ID"`
}

type OneBotConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_ONEBOT_ENABLED"`
	WSUrl              string              `json:"ws_url"                  env:"ODOOCLAW_CHANNELS_ONEBOT_WS_URL"`
	AccessToken        string              `json:"access_token"            env:"ODOOCLAW_CHANNELS_ONEBOT_ACCESS_TOKEN"`
	ReconnectInterval  int                 `json:"reconnect_interval"      env:"ODOOCLAW_CHANNELS_ONEBOT_RECONNECT_INTERVAL"`
	GroupTriggerPrefix []string            `json:"group_trigger_prefix"    env:"ODOOCLAW_CHANNELS_ONEBOT_GROUP_TRIGGER_PREFIX"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_ONEBOT_ALLOW_FROM"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	Typing             TypingConfig        `json:"typing,omitempty"`
	Placeholder        PlaceholderConfig   `json:"placeholder,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_ONEBOT_REASONING_CHANNEL_ID"`
}

type WeComConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_WECOM_ENABLED"`
	Token              string              `json:"token"                   env:"ODOOCLAW_CHANNELS_WECOM_TOKEN"`
	EncodingAESKey     string              `json:"encoding_aes_key"        env:"ODOOCLAW_CHANNELS_WECOM_ENCODING_AES_KEY"`
	WebhookURL         string              `json:"webhook_url"             env:"ODOOCLAW_CHANNELS_WECOM_WEBHOOK_URL"`
	WebhookHost        string              `json:"webhook_host"            env:"ODOOCLAW_CHANNELS_WECOM_WEBHOOK_HOST"`
	WebhookPort        int                 `json:"webhook_port"            env:"ODOOCLAW_CHANNELS_WECOM_WEBHOOK_PORT"`
	WebhookPath        string              `json:"webhook_path"            env:"ODOOCLAW_CHANNELS_WECOM_WEBHOOK_PATH"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_WECOM_ALLOW_FROM"`
	ReplyTimeout       int                 `json:"reply_timeout"           env:"ODOOCLAW_CHANNELS_WECOM_REPLY_TIMEOUT"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_WECOM_REASONING_CHANNEL_ID"`
}

type WeComAppConfig struct {
	Enabled            bool                `json:"enabled"                 env:"ODOOCLAW_CHANNELS_WECOM_APP_ENABLED"`
	CorpID             string              `json:"corp_id"                 env:"ODOOCLAW_CHANNELS_WECOM_APP_CORP_ID"`
	CorpSecret         string              `json:"corp_secret"             env:"ODOOCLAW_CHANNELS_WECOM_APP_CORP_SECRET"`
	AgentID            int64               `json:"agent_id"                env:"ODOOCLAW_CHANNELS_WECOM_APP_AGENT_ID"`
	Token              string              `json:"token"                   env:"ODOOCLAW_CHANNELS_WECOM_APP_TOKEN"`
	EncodingAESKey     string              `json:"encoding_aes_key"        env:"ODOOCLAW_CHANNELS_WECOM_APP_ENCODING_AES_KEY"`
	WebhookHost        string              `json:"webhook_host"            env:"ODOOCLAW_CHANNELS_WECOM_APP_WEBHOOK_HOST"`
	WebhookPort        int                 `json:"webhook_port"            env:"ODOOCLAW_CHANNELS_WECOM_APP_WEBHOOK_PORT"`
	WebhookPath        string              `json:"webhook_path"            env:"ODOOCLAW_CHANNELS_WECOM_APP_WEBHOOK_PATH"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"              env:"ODOOCLAW_CHANNELS_WECOM_APP_ALLOW_FROM"`
	ReplyTimeout       int                 `json:"reply_timeout"           env:"ODOOCLAW_CHANNELS_WECOM_APP_REPLY_TIMEOUT"`
	GroupTrigger       GroupTriggerConfig  `json:"group_trigger,omitempty"`
	ReasoningChannelID string              `json:"reasoning_channel_id"    env:"ODOOCLAW_CHANNELS_WECOM_APP_REASONING_CHANNEL_ID"`
}

type WeComAIBotConfig struct {
	Enabled            bool                `json:"enabled"              env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_ENABLED"`
	Token              string              `json:"token"                env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_TOKEN"`
	EncodingAESKey     string              `json:"encoding_aes_key"     env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_ENCODING_AES_KEY"`
	WebhookPath        string              `json:"webhook_path"         env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_WEBHOOK_PATH"`
	AllowFrom          FlexibleStringSlice `json:"allow_from"           env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_ALLOW_FROM"`
	ReplyTimeout       int                 `json:"reply_timeout"        env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_REPLY_TIMEOUT"`
	MaxSteps           int                 `json:"max_steps"            env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_MAX_STEPS"`       // Maximum streaming steps
	WelcomeMessage     string              `json:"welcome_message"      env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_WELCOME_MESSAGE"` // Sent on enter_chat event; empty = no welcome
	ReasoningChannelID string              `json:"reasoning_channel_id" env:"ODOOCLAW_CHANNELS_WECOM_AIBOT_REASONING_CHANNEL_ID"`
}

type PicoConfig struct {
	Enabled         bool                `json:"enabled"                     env:"ODOOCLAW_CHANNELS_PICO_ENABLED"`
	Token           string              `json:"token"                       env:"ODOOCLAW_CHANNELS_PICO_TOKEN"`
	AllowTokenQuery bool                `json:"allow_token_query,omitempty"`
	AllowOrigins    []string            `json:"allow_origins,omitempty"`
	PingInterval    int                 `json:"ping_interval,omitempty"`
	ReadTimeout     int                 `json:"read_timeout,omitempty"`
	WriteTimeout    int                 `json:"write_timeout,omitempty"`
	MaxConnections  int                 `json:"max_connections,omitempty"`
	AllowFrom       FlexibleStringSlice `json:"allow_from"                  env:"ODOOCLAW_CHANNELS_PICO_ALLOW_FROM"`
	Placeholder     PlaceholderConfig   `json:"placeholder,omitempty"`
}

type HeartbeatConfig struct {
	Enabled  bool `json:"enabled"  env:"ODOOCLAW_HEARTBEAT_ENABLED"`
	Interval int  `json:"interval" env:"ODOOCLAW_HEARTBEAT_INTERVAL"` // minutes, min 5
}

type DevicesConfig struct {
	Enabled    bool `json:"enabled"     env:"ODOOCLAW_DEVICES_ENABLED"`
	MonitorUSB bool `json:"monitor_usb" env:"ODOOCLAW_DEVICES_MONITOR_USB"`
}

// MultimodelConfig configures the multi-model architecture.
// When enabled, user messages are classified by intent and routed to
// specialized models (tool calling, summarization) instead of always
// using the primary LLM.
type MultimodelConfig struct {
	Enabled    bool                   `json:"enabled"`
	Classifier ClassifierConfig       `json:"classifier"`
	Router     MultimodelRouterConfig `json:"router"`
}

// ClassifierConfig configures the intent classifier model.
type ClassifierConfig struct {
	Endpoint string `json:"endpoint"` // e.g. "http://n100:8080/v1"
	APIKey   string `json:"api_key"`  // Often empty for local llama.cpp
	Model    string `json:"model"`    // e.g. "local-model"
}

// MultimodelRouterConfig configures model routing per intent.
type MultimodelRouterConfig struct {
	ToolCalling ModelEndpointConfig `json:"tool_calling"`
	Summarizer  ModelEndpointConfig `json:"summarizer"`
	Complex     ModelEndpointConfig `json:"complex"`
}

// ModelEndpointConfig describes a model endpoint for the multi-model pipeline.
type ModelEndpointConfig struct {
	Endpoint    string  `json:"endpoint"` // e.g. "http://n100:8080/v1"
	ModelID     string  `json:"model_id"` // e.g. "qwen2.5-1.5b-lora"
	MaxTokens   int     `json:"max_tokens"`
	Temperature float64 `json:"temperature"`
}

type ProvidersConfig struct {
	Anthropic     ProviderConfig       `json:"anthropic" envPrefix:"ODOOCLAW_PROVIDERS_ANTHROPIC_"`
	OpenAI        OpenAIProviderConfig `json:"openai" envPrefix:"ODOOCLAW_PROVIDERS_OPENAI_"`
	LiteLLM       ProviderConfig       `json:"litellm" envPrefix:"ODOOCLAW_PROVIDERS_LITELLM_"`
	OpenRouter    ProviderConfig       `json:"openrouter" envPrefix:"ODOOCLAW_PROVIDERS_OPENROUTER_"`
	Groq          ProviderConfig       `json:"groq" envPrefix:"ODOOCLAW_PROVIDERS_GROQ_"`
	Zhipu         ProviderConfig       `json:"zhipu" envPrefix:"ODOOCLAW_PROVIDERS_ZHIPU_"`
	VLLM          ProviderConfig       `json:"vllm" envPrefix:"ODOOCLAW_PROVIDERS_VLLM_"`
	Gemini        ProviderConfig       `json:"gemini" envPrefix:"ODOOCLAW_PROVIDERS_GEMINI_"`
	Nvidia        ProviderConfig       `json:"nvidia" envPrefix:"ODOOCLAW_PROVIDERS_NVIDIA_"`
	Ollama        ProviderConfig       `json:"ollama" envPrefix:"ODOOCLAW_PROVIDERS_OLLAMA_"`
	Moonshot      ProviderConfig       `json:"moonshot" envPrefix:"ODOOCLAW_PROVIDERS_MOONSHOT_"`
	ShengSuanYun  ProviderConfig       `json:"shengsuanyun" envPrefix:"ODOOCLAW_PROVIDERS_SHENGSUANYUN_"`
	DeepSeek      ProviderConfig       `json:"deepseek" envPrefix:"ODOOCLAW_PROVIDERS_DEEPSEEK_"`
	Cerebras      ProviderConfig       `json:"cerebras" envPrefix:"ODOOCLAW_PROVIDERS_CEREBRAS_"`
	VolcEngine    ProviderConfig       `json:"volcengine" envPrefix:"ODOOCLAW_PROVIDERS_VOLCENGINE_"`
	GitHubCopilot ProviderConfig       `json:"github_copilot" envPrefix:"ODOOCLAW_PROVIDERS_GITHUB_COPILOT_"`
	Antigravity   ProviderConfig       `json:"antigravity" envPrefix:"ODOOCLAW_PROVIDERS_ANTIGRAVITY_"`
	Qwen          ProviderConfig       `json:"qwen" envPrefix:"ODOOCLAW_PROVIDERS_QWEN_"`
	Mistral       ProviderConfig       `json:"mistral" envPrefix:"ODOOCLAW_PROVIDERS_MISTRAL_"`
}

// IsEmpty checks if all provider configs are empty (no API keys or API bases set)
// Note: WebSearch is an optimization option and doesn't count as "non-empty"
func (p ProvidersConfig) IsEmpty() bool {
	return p.Anthropic.APIKey == "" && p.Anthropic.APIBase == "" &&
		p.OpenAI.APIKey == "" && p.OpenAI.APIBase == "" &&
		p.LiteLLM.APIKey == "" && p.LiteLLM.APIBase == "" &&
		p.OpenRouter.APIKey == "" && p.OpenRouter.APIBase == "" &&
		p.Groq.APIKey == "" && p.Groq.APIBase == "" &&
		p.Zhipu.APIKey == "" && p.Zhipu.APIBase == "" &&
		p.VLLM.APIKey == "" && p.VLLM.APIBase == "" &&
		p.Gemini.APIKey == "" && p.Gemini.APIBase == "" &&
		p.Nvidia.APIKey == "" && p.Nvidia.APIBase == "" &&
		p.Ollama.APIKey == "" && p.Ollama.APIBase == "" &&
		p.Moonshot.APIKey == "" && p.Moonshot.APIBase == "" &&
		p.ShengSuanYun.APIKey == "" && p.ShengSuanYun.APIBase == "" &&
		p.DeepSeek.APIKey == "" && p.DeepSeek.APIBase == "" &&
		p.Cerebras.APIKey == "" && p.Cerebras.APIBase == "" &&
		p.VolcEngine.APIKey == "" && p.VolcEngine.APIBase == "" &&
		p.GitHubCopilot.APIKey == "" && p.GitHubCopilot.APIBase == "" &&
		p.Antigravity.APIKey == "" && p.Antigravity.APIBase == "" &&
		p.Qwen.APIKey == "" && p.Qwen.APIBase == "" &&
		p.Mistral.APIKey == "" && p.Mistral.APIBase == ""
}

// MarshalJSON implements custom JSON marshaling for ProvidersConfig
// to omit the entire section when empty
func (p ProvidersConfig) MarshalJSON() ([]byte, error) {
	if p.IsEmpty() {
		return []byte("null"), nil
	}
	type Alias ProvidersConfig
	return json.Marshal((*Alias)(&p))
}

type ProviderConfig struct {
	APIKey         string `json:"api_key"                   env:"API_KEY"`
	APIBase        string `json:"api_base"                  env:"API_BASE"`
	Proxy          string `json:"proxy,omitempty"           env:"PROXY"`
	RequestTimeout int    `json:"request_timeout,omitempty" env:"REQUEST_TIMEOUT"`
	AuthMethod     string `json:"auth_method,omitempty"     env:"AUTH_METHOD"`
	ConnectMode    string `json:"connect_mode,omitempty"    env:"CONNECT_MODE"` // only for Github Copilot, `stdio` or `grpc`
}

type OpenAIProviderConfig struct {
	ProviderConfig
	WebSearch bool `json:"web_search" env:"WEB_SEARCH"`
}

// ModelConfig represents a model-centric provider configuration.
// It allows adding new providers (especially OpenAI-compatible ones) via configuration only.
// The model field uses protocol prefix format: [protocol/]model-identifier
// Supported protocols: openai, anthropic, antigravity, claude-cli, codex-cli, github-copilot
// Default protocol is "openai" if no prefix is specified.
type ModelConfig struct {
	// Required fields
	ModelName string `json:"model_name"` // User-facing alias for the model
	Model     string `json:"model"`      // Protocol/model-identifier (e.g., "openai/gpt-4o", "anthropic/claude-sonnet-4.6")

	// HTTP-based providers
	APIBase string `json:"api_base,omitempty"` // API endpoint URL
	APIKey  string `json:"api_key"`            // API authentication key
	Proxy   string `json:"proxy,omitempty"`    // HTTP proxy URL

	// Special providers (CLI-based, OAuth, etc.)
	AuthMethod  string `json:"auth_method,omitempty"`  // Authentication method: oauth, token
	ConnectMode string `json:"connect_mode,omitempty"` // Connection mode: stdio, grpc
	Workspace   string `json:"workspace,omitempty"`    // Workspace path for CLI-based providers

	// Optional optimizations
	RPM            int    `json:"rpm,omitempty"`              // Requests per minute limit
	MaxTokensField string `json:"max_tokens_field,omitempty"` // Field name for max tokens (e.g., "max_completion_tokens")
	RequestTimeout int    `json:"request_timeout,omitempty"`

	// PromptToolsInText forces tools to be injected as plain text in the system
	// prompt instead of being sent as OpenAI JSON function schemas. Defaults to
	// the automatic heuristic (isLocalSmallModel) when nil: fine-tuned Qwen
	// 0.5B/1.5B (v25e) need text injection, while native-tool-calling
	// fine-tunes (v26-native) require the native "tools" array to reach 100%
	// exact-match. Set explicitly per model when the heuristic is wrong.
	PromptToolsInText *bool `json:"prompt_tools_in_text,omitempty"`

	// MaxCloudToolsInPrompt overrides the default cap (~64) on how many tools
	// are sent to non-local (cloud) models. Cloud providers have a hard limit
	// of 128 tools; OdooClaw exposes 133+. When nil, the built-in default is
	// used. Local small models are unaffected — their cap stays fixed at 5.
	MaxCloudToolsInPrompt *int `json:"max_cloud_tools_in_prompt,omitempty"`

	// MaxTools overrides every other cap, including the local-small-model
	// heuristic. 0 means "no cap": every registered tool is sent to the model.
	// Use it for local models that do native tool calling and can handle the
	// full catalogue (the cap must never be the reason a tool is unreachable).
	MaxTools *int `json:"max_tools,omitempty"`

	// ToolMode pins how tool definitions are delivered: "native" sends the
	// OpenAI tools array, "text" injects them as plain text in the system
	// prompt. Empty (default) keeps the name-based heuristic.
	ToolMode string `json:"tool_mode,omitempty"` // native | text | ""

	// SupportsVision / SupportsAudio declare multimodal capability so the
	// engine does not have to infer it from the model name.
	SupportsVision *bool `json:"supports_vision,omitempty"`
	SupportsAudio  *bool `json:"supports_audio,omitempty"`
}

// Validate checks if the ModelConfig has all required fields.
func (c *ModelConfig) Validate() error {
	if c.ModelName == "" {
		return fmt.Errorf("model_name is required")
	}
	if c.Model == "" {
		return fmt.Errorf("model is required")
	}
	return nil
}

type GatewayConfig struct {
	Host string           `json:"host" env:"ODOOCLAW_GATEWAY_HOST"`
	Port int              `json:"port" env:"ODOOCLAW_GATEWAY_PORT"`
	TLS  GatewayTLSConfig `json:"tls,omitempty"`
}

type GatewayTLSConfig struct {
	Enabled  bool   `json:"enabled,omitempty"   env:"ODOOCLAW_GATEWAY_TLS_ENABLED"`
	CertFile string `json:"cert_file,omitempty" env:"ODOOCLAW_GATEWAY_TLS_CERT_FILE"`
	KeyFile  string `json:"key_file,omitempty"  env:"ODOOCLAW_GATEWAY_TLS_KEY_FILE"`
}

type BraveConfig struct {
	Enabled    bool   `json:"enabled"     env:"ODOOCLAW_TOOLS_WEB_BRAVE_ENABLED"`
	APIKey     string `json:"api_key"     env:"ODOOCLAW_TOOLS_WEB_BRAVE_API_KEY"`
	MaxResults int    `json:"max_results" env:"ODOOCLAW_TOOLS_WEB_BRAVE_MAX_RESULTS"`
}

type TavilyConfig struct {
	Enabled    bool   `json:"enabled"     env:"ODOOCLAW_TOOLS_WEB_TAVILY_ENABLED"`
	APIKey     string `json:"api_key"     env:"ODOOCLAW_TOOLS_WEB_TAVILY_API_KEY"`
	BaseURL    string `json:"base_url"    env:"ODOOCLAW_TOOLS_WEB_TAVILY_BASE_URL"`
	MaxResults int    `json:"max_results" env:"ODOOCLAW_TOOLS_WEB_TAVILY_MAX_RESULTS"`
}

type DuckDuckGoConfig struct {
	Enabled    bool `json:"enabled"     env:"ODOOCLAW_TOOLS_WEB_DUCKDUCKGO_ENABLED"`
	MaxResults int  `json:"max_results" env:"ODOOCLAW_TOOLS_WEB_DUCKDUCKGO_MAX_RESULTS"`
}

type PerplexityConfig struct {
	Enabled    bool   `json:"enabled"     env:"ODOOCLAW_TOOLS_WEB_PERPLEXITY_ENABLED"`
	APIKey     string `json:"api_key"     env:"ODOOCLAW_TOOLS_WEB_PERPLEXITY_API_KEY"`
	MaxResults int    `json:"max_results" env:"ODOOCLAW_TOOLS_WEB_PERPLEXITY_MAX_RESULTS"`
}

type WebToolsConfig struct {
	Brave      BraveConfig      `json:"brave"`
	Tavily     TavilyConfig     `json:"tavily"`
	DuckDuckGo DuckDuckGoConfig `json:"duckduckgo"`
	Perplexity PerplexityConfig `json:"perplexity"`
	// Proxy is an optional proxy URL for web tools (http/https/socks5/socks5h).
	// For authenticated proxies, prefer HTTP_PROXY/HTTPS_PROXY env vars instead of embedding credentials in config.
	Proxy           string `json:"proxy,omitempty"             env:"ODOOCLAW_TOOLS_WEB_PROXY"`
	FetchLimitBytes int64  `json:"fetch_limit_bytes,omitempty" env:"ODOOCLAW_TOOLS_WEB_FETCH_LIMIT_BYTES"`
}

type CronToolsConfig struct {
	ExecTimeoutMinutes int `json:"exec_timeout_minutes" env:"ODOOCLAW_TOOLS_CRON_EXEC_TIMEOUT_MINUTES"` // 0 means no timeout
}

type ExecConfig struct {
	EnableDenyPatterns  bool     `json:"enable_deny_patterns"  env:"ODOOCLAW_TOOLS_EXEC_ENABLE_DENY_PATTERNS"`
	CustomDenyPatterns  []string `json:"custom_deny_patterns"  env:"ODOOCLAW_TOOLS_EXEC_CUSTOM_DENY_PATTERNS"`
	CustomAllowPatterns []string `json:"custom_allow_patterns" env:"ODOOCLAW_TOOLS_EXEC_CUSTOM_ALLOW_PATTERNS"`
}

type MediaCleanupConfig struct {
	Enabled  bool `json:"enabled"          env:"ODOOCLAW_MEDIA_CLEANUP_ENABLED"`
	MaxAge   int  `json:"max_age_minutes"  env:"ODOOCLAW_MEDIA_CLEANUP_MAX_AGE"`
	Interval int  `json:"interval_minutes" env:"ODOOCLAW_MEDIA_CLEANUP_INTERVAL"`
}

type ToolsConfig struct {
	AllowReadPaths  []string             `json:"allow_read_paths"  env:"ODOOCLAW_TOOLS_ALLOW_READ_PATHS"`
	AllowWritePaths []string             `json:"allow_write_paths" env:"ODOOCLAW_TOOLS_ALLOW_WRITE_PATHS"`
	Web             WebToolsConfig       `json:"web"`
	Cron            CronToolsConfig      `json:"cron"`
	Exec            ExecConfig           `json:"exec"`
	Skills          SkillsToolsConfig    `json:"skills"`
	MediaCleanup    MediaCleanupConfig   `json:"media_cleanup"`
	MCP             MCPConfig            `json:"mcp"`
	Selection       ToolsSelectionConfig `json:"selection"`
	Claims          ClaimsGuardConfig    `json:"claims"`
	History         ToolsHistoryConfig   `json:"history"`
}

// DefaultMaxHistoryMessages caps the conversation history sent to the model
// when tools.history.max_messages is unset. A long chatter thread otherwise
// overflows the context window and the run answers "Context window exceeded"
// instead of the user.
const DefaultMaxHistoryMessages = 40

// ToolsHistoryConfig controls how much conversation history reaches the model.
type ToolsHistoryConfig struct {
	// MaxMessages is the most history messages kept per request, system
	// prompt excluded. 0 means DefaultMaxHistoryMessages; a negative value
	// disables the cap.
	MaxMessages int `json:"max_messages" env:"ODOOCLAW_TOOLS_HISTORY_MAX_MESSAGES"`
}

// GetMaxMessages returns the effective history cap: the configured value, or
// DefaultMaxHistoryMessages when it is unset.
func (c ToolsHistoryConfig) GetMaxMessages() int {
	if c.MaxMessages == 0 {
		return DefaultMaxHistoryMessages
	}
	return c.MaxMessages
}

// ClaimsGuardConfig controls the veracity guard on the final answer. The guard
// replaces (or annotates) an answer that claims a change the run never applied.
type ClaimsGuardConfig struct {
	// Guard enables the check. Unset means enabled: a nil value keeps the
	// product rule on for configs that predate this field.
	Guard *bool `json:"guard,omitempty" env:"ODOOCLAW_TOOLS_CLAIMS_GUARD"`
	// Steering keeps the one-narrative-per-session instruction in front of
	// the model once the session has ledger activity. Unset means enabled.
	Steering *bool `json:"steering,omitempty" env:"ODOOCLAW_TOOLS_CLAIMS_STEERING"`
}

// Enabled reports the effective value of the guard.
func (c ClaimsGuardConfig) Enabled() bool {
	return c.Guard == nil || *c.Guard
}

// SteeringEnabled reports the effective value of the narrative steering.
func (c ClaimsGuardConfig) SteeringEnabled() bool {
	return c.Steering == nil || *c.Steering
}

// ToolsSelectionConfig controls the per-turn short tool list. The full
// catalogue is always loaded in the registry; this only decides what is
// shown to the model on each turn.
type ToolsSelectionConfig struct {
	// Mode is "dynamic" (short list per turn, the default) or "all"
	// (every registered tool, the legacy behaviour).
	Mode string `json:"mode" env:"ODOOCLAW_TOOLS_SELECTION_MODE"`
	// MaxTools caps the short list. 0 means the built-in default (14).
	MaxTools int `json:"max_tools" env:"ODOOCLAW_TOOLS_SELECTION_MAX_TOOLS"`
	// Always lists tool names that must never be missing from the short
	// list. find_tools is added automatically when registered.
	Always []string `json:"always" env:"ODOOCLAW_TOOLS_SELECTION_ALWAYS"`
	// Areas lists the workspace's active functional areas (accounting,
	// sales, inventory...). When empty, tools are not filtered by area.
	Areas []string `json:"areas" env:"ODOOCLAW_TOOLS_SELECTION_AREAS"`
}

type SkillsToolsConfig struct {
	Registries            SkillsRegistriesConfig      `json:"registries"`
	MaxConcurrentSearches int                         `json:"max_concurrent_searches" env:"ODOOCLAW_SKILLS_MAX_CONCURRENT_SEARCHES"`
	SearchCache           SearchCacheConfig           `json:"search_cache"`
	SelfImprovement       SkillsSelfImprovementConfig `json:"self_improvement"`
}

// SkillsSelfImprovementConfig controls the learned-skill store: the agent can
// write, patch, list, view and roll back its own skills during work.
type SkillsSelfImprovementConfig struct {
	// Enabled turns the skill_* tools and the "Learned skills" prompt index
	// on. Unset means enabled, the product default.
	Enabled *bool `json:"enabled,omitempty" env:"ODOOCLAW_SKILLS_SELF_IMPROVEMENT_ENABLED"`
	// Mode is "auto" (default: writes are active immediately) or "propose"
	// (new skills and patches are stored as proposed and stay out of the
	// prompt index until promoted).
	Mode string `json:"mode" env:"ODOOCLAW_SKILLS_SELF_IMPROVEMENT_MODE"`
	// Steering keeps the skill_* tools in front of the model when the store
	// has content and when the user message asks to learn something, instead
	// of leaving them to per-turn scoring. Unset means enabled.
	Steering *bool `json:"steering,omitempty" env:"ODOOCLAW_SKILLS_SELF_IMPROVEMENT_STEERING"`
	// PromoteOnSessionClose decides whether closing a session can turn its
	// procedure into a proposed skill. Unset means enabled; false makes a
	// close write the close summary and nothing else.
	PromoteOnSessionClose *bool `json:"promote_on_session_close,omitempty" env:"ODOOCLAW_SKILLS_SELF_IMPROVEMENT_PROMOTE_ON_SESSION_CLOSE"`
}

// PromoteOnSessionCloseEnabled reports the session-close promotion switch.
// Unset means enabled: a finished session that documented a procedure is the
// cheapest source of a new skill the agent has.
func (c SkillsSelfImprovementConfig) PromoteOnSessionCloseEnabled() bool {
	return c.PromoteOnSessionClose == nil || *c.PromoteOnSessionClose
}

// IsEnabled reports the effective self-improvement switch.
func (c SkillsSelfImprovementConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// SteeringEnabled reports the effective steering switch. Unset means enabled:
// the measured failure mode was a model that never saw skill_write, so the
// reinforcement is the product default.
func (c SkillsSelfImprovementConfig) SteeringEnabled() bool {
	return c.Steering == nil || *c.Steering
}

// EffectiveMode returns "auto" or "propose"; anything else falls back to
// "auto" so a typo never blocks learning silently.
func (c SkillsSelfImprovementConfig) EffectiveMode() string {
	if strings.EqualFold(strings.TrimSpace(c.Mode), "propose") {
		return "propose"
	}
	return "auto"
}

type SearchCacheConfig struct {
	MaxSize    int `json:"max_size"    env:"ODOOCLAW_SKILLS_SEARCH_CACHE_MAX_SIZE"`
	TTLSeconds int `json:"ttl_seconds" env:"ODOOCLAW_SKILLS_SEARCH_CACHE_TTL_SECONDS"`
}

type SkillsRegistriesConfig struct {
	ClawHub ClawHubRegistryConfig `json:"clawhub"`
}

type ClawHubRegistryConfig struct {
	Enabled         bool   `json:"enabled"           env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_ENABLED"`
	BaseURL         string `json:"base_url"          env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_BASE_URL"`
	AuthToken       string `json:"auth_token"        env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_AUTH_TOKEN"`
	SearchPath      string `json:"search_path"       env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_SEARCH_PATH"`
	SkillsPath      string `json:"skills_path"       env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_SKILLS_PATH"`
	DownloadPath    string `json:"download_path"     env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_DOWNLOAD_PATH"`
	Timeout         int    `json:"timeout"           env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_TIMEOUT"`
	MaxZipSize      int    `json:"max_zip_size"      env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_MAX_ZIP_SIZE"`
	MaxResponseSize int    `json:"max_response_size" env:"ODOOCLAW_SKILLS_REGISTRIES_CLAWHUB_MAX_RESPONSE_SIZE"`
}

// MCPServerConfig defines configuration for a single MCP server
type MCPServerConfig struct {
	// Enabled indicates whether this MCP server is active
	Enabled bool `json:"enabled"`
	// Command is the executable to run (e.g., "npx", "python", "/path/to/server")
	Command string `json:"command"`
	// Args are the arguments to pass to the command
	Args []string `json:"args,omitempty"`
	// Env are environment variables to set for the server process (stdio only)
	Env map[string]string `json:"env,omitempty"`
	// EnvFile is the path to a file containing environment variables (stdio only)
	EnvFile string `json:"env_file,omitempty"`
	// Type is "stdio", "sse", or "http" (default: stdio if command is set, sse if url is set)
	Type string `json:"type,omitempty"`
	// URL is used for SSE/HTTP transport
	URL string `json:"url,omitempty"`
	// Headers are HTTP headers to send with requests (sse/http only)
	Headers map[string]string `json:"headers,omitempty"`
	// ExcludeFromAutoRegister keeps the server connected for internal callers
	// while preventing its tools from being exposed globally to agents.
	ExcludeFromAutoRegister bool `json:"exclude_from_auto_register,omitempty"`
}

// MCPConfig defines configuration for all MCP servers
type MCPConfig struct {
	// Enabled globally enables/disables MCP integration
	Enabled bool `json:"enabled" env:"ODOOCLAW_TOOLS_MCP_ENABLED"`
	// Servers is a map of server name to server configuration
	Servers map[string]MCPServerConfig `json:"servers,omitempty"`
}

func LoadConfig(path string) (*Config, error) {
	cfg := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, err
	}

	// Pre-scan the JSON to check how many model_list entries the user provided.
	// Go's JSON decoder reuses existing slice backing-array elements rather than
	// zero-initializing them, so fields absent from the user's JSON (e.g. api_base)
	// would silently inherit values from the DefaultConfig template at the same
	// index position. We only reset cfg.ModelList when the user actually provides
	// entries; when count is 0 we keep DefaultConfig's built-in list as fallback.
	var tmp Config
	if err := json.Unmarshal(data, &tmp); err != nil {
		return nil, err
	}
	if len(tmp.ModelList) > 0 {
		cfg.ModelList = nil
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, err
	}

	if err := env.Parse(cfg); err != nil {
		return nil, err
	}
	cfg.ensureDefaultMCPServers()

	// Migrate legacy channel config fields to new unified structures
	cfg.migrateChannelConfigs()

	// Auto-migrate: if only legacy providers config exists, convert to model_list
	if len(cfg.ModelList) == 0 && cfg.HasProvidersConfig() {
		cfg.ModelList = ConvertProvidersToModelList(cfg)
	}

	// Validate model_list for uniqueness and required fields
	if err := cfg.ValidateModelList(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (c *Config) migrateChannelConfigs() {
	// Discord: mention_only -> group_trigger.mention_only
	if c.Channels.Discord.MentionOnly && !c.Channels.Discord.GroupTrigger.MentionOnly {
		c.Channels.Discord.GroupTrigger.MentionOnly = true
	}

	// OneBot: group_trigger_prefix -> group_trigger.prefixes
	if len(c.Channels.OneBot.GroupTriggerPrefix) > 0 &&
		len(c.Channels.OneBot.GroupTrigger.Prefixes) == 0 {
		c.Channels.OneBot.GroupTrigger.Prefixes = c.Channels.OneBot.GroupTriggerPrefix
	}
}

func SaveConfig(path string, cfg *Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	// Use unified atomic write utility with explicit sync for flash storage reliability.
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

func (c *Config) WorkspacePath() string {
	return expandHome(c.Agents.Defaults.Workspace)
}

func (c *Config) GetAPIKey() string {
	if c.Providers.OpenRouter.APIKey != "" {
		return c.Providers.OpenRouter.APIKey
	}
	if c.Providers.Anthropic.APIKey != "" {
		return c.Providers.Anthropic.APIKey
	}
	if c.Providers.OpenAI.APIKey != "" {
		return c.Providers.OpenAI.APIKey
	}
	if c.Providers.Gemini.APIKey != "" {
		return c.Providers.Gemini.APIKey
	}
	if c.Providers.Zhipu.APIKey != "" {
		return c.Providers.Zhipu.APIKey
	}
	if c.Providers.Groq.APIKey != "" {
		return c.Providers.Groq.APIKey
	}
	if c.Providers.VLLM.APIKey != "" {
		return c.Providers.VLLM.APIKey
	}
	if c.Providers.ShengSuanYun.APIKey != "" {
		return c.Providers.ShengSuanYun.APIKey
	}
	if c.Providers.Cerebras.APIKey != "" {
		return c.Providers.Cerebras.APIKey
	}
	return ""
}

func (c *Config) GetAPIBase() string {
	if c.Providers.OpenRouter.APIKey != "" {
		if c.Providers.OpenRouter.APIBase != "" {
			return c.Providers.OpenRouter.APIBase
		}
		return "https://openrouter.ai/api/v1"
	}
	if c.Providers.Zhipu.APIKey != "" {
		return c.Providers.Zhipu.APIBase
	}
	if c.Providers.VLLM.APIKey != "" && c.Providers.VLLM.APIBase != "" {
		return c.Providers.VLLM.APIBase
	}
	return ""
}

func expandHome(path string) string {
	if path == "" {
		return path
	}
	if path[0] == '~' {
		home, _ := os.UserHomeDir()
		if len(path) > 1 && path[1] == '/' {
			return home + path[1:]
		}
		return home
	}
	return path
}

// GetModelConfig returns the ModelConfig for the given model name.
// If multiple configs exist with the same model_name, it uses round-robin
// selection for load balancing. Returns an error if the model is not found.
func (c *Config) GetModelConfig(modelName string) (*ModelConfig, error) {
	matches := c.findMatches(modelName)
	if len(matches) == 0 {
		return nil, fmt.Errorf("model %q not found in model_list or providers", modelName)
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}

	// Multiple configs - use round-robin for load balancing
	idx := rrCounter.Add(1) % uint64(len(matches))
	return &matches[idx], nil
}

// findMatches finds all ModelConfig entries with the given model_name.
func (c *Config) findMatches(modelName string) []ModelConfig {
	var matches []ModelConfig
	for i := range c.ModelList {
		if c.ModelList[i].ModelName == modelName {
			matches = append(matches, c.ModelList[i])
		}
	}
	return matches
}

// HasProvidersConfig checks if any provider in the old providers config has configuration.
func (c *Config) HasProvidersConfig() bool {
	return !c.Providers.IsEmpty()
}

// ValidateModelList validates all ModelConfig entries in the model_list.
// It checks that each model config is valid.
// Note: Multiple entries with the same model_name are allowed for load balancing.
func (c *Config) ValidateModelList() error {
	for i := range c.ModelList {
		if err := c.ModelList[i].Validate(); err != nil {
			return fmt.Errorf("model_list[%d]: %w", i, err)
		}
	}
	return nil
}
