package voice

import (
	"strings"

	"github.com/nicolasramos/odooclaw/pkg/config"
)

// WebSettings is the resolved voice-web configuration: config values with
// defaults applied and hard caps (spec D4) enforced. Both the channel and the
// agent loop read it, so the caps live in exactly one place.
type WebSettings struct {
	Enabled            bool
	TokenSecret        string
	PublicURL          string
	Model              string
	MaxTokens          int
	Temperature        float64
	VoiceInstruction   string
	MaxTools           int
	MaxToolIterations  int
	ToolResultMaxChars int

	MaxConcurrentCalls     int
	MaxCallsPerUser        int
	MaxDurationSeconds     int
	MaxToolCalls           int
	MaxCostUSD             float64
	CostUSDPer1KTokens     float64
	SilenceTimeoutSeconds  int
	HoldPromptAfterSeconds int

	CaptureRate int
	SampleRate  int

	VadThreshold int
	MinSpeechMS  int
	MinSilenceMS int

	AuthTimeoutSeconds int

	Greeting         string
	HoldPrompt       string
	SilenceWarning   string
	DurationWarning  string
	CostWarning      string
	ToolLimitWarning string
	ErrorPrompt      string
	Farewell         string

	MetricsToken string
	MetricsKeep  int

	Language string
	Voice    string
}

// Hard caps from the spec: a voice turn must stay small enough for the local
// model budget (D4).
const (
	hardMaxTokens = 256
	hardMaxTools  = 8
)

const (
	defaultVoiceName     = "Alba"
	defaultLanguage      = "es"
	defaultSampleRate    = 24000
	defaultCaptureRate   = 16000
	defaultMaxTokens     = 256
	defaultMaxTools      = 8
	defaultMaxToolIters  = 4
	defaultToolCallCap   = 20
	defaultToolResChars  = 1500
	defaultConcurrency   = 2
	defaultPerUser       = 1
	defaultDurationS     = 600
	defaultSilenceS      = 30
	defaultHoldPromptS   = 2
	defaultAuthTimeoutS  = 5
	defaultMetricsKeep   = 100
	defaultVadThreshold  = 500
	defaultMinSpeechMS   = 400
	defaultMinSilenceMS  = 700
	defaultTemperature   = 0.2
	defaultVoiceInstr    = "Responde en 1 a 3 frases, en español, sin markdown ni listas."
	defaultGreeting      = "Hola, ¿en qué puedo ayudarte?"
	defaultHoldPrompt    = "Dame un momento, por favor."
	defaultSilenceWarn   = "¿Sigues ahí? Si no hay sonido, cerraré la llamada."
	defaultDurationWarn  = "La llamada va a cerrar pronto por duración."
	defaultCostWarn      = "Has alcanzado el presupuesto de esta llamada."
	defaultToolLimitWarn = "Has usado demasiadas herramientas en esta llamada; la voy a cerrar."
	defaultErrorPrompt   = "Hubo un problema con el audio. ¿Puedes repetirlo?"
	defaultFarewell      = "Hasta luego."
)

func orInt(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func orText(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return strings.TrimSpace(v)
}

// ResolveWebSettings applies the defaults and clamps the hard caps. It never
// fails: validation of the fail-closed preconditions lives in the channel
// constructor, not here.
func ResolveWebSettings(c config.VoiceWebConfig) WebSettings {
	w := WebSettings{
		Enabled:            c.Enabled,
		TokenSecret:        strings.TrimSpace(c.TokenSecret),
		PublicURL:          strings.TrimRight(strings.TrimSpace(c.PublicURL), "/"),
		Model:              strings.TrimSpace(c.Model),
		MaxTokens:          minInt(orInt(c.MaxTokens, defaultMaxTokens), hardMaxTokens),
		Temperature:        defaultTemperature,
		VoiceInstruction:   orText(c.VoiceInstruction, defaultVoiceInstr),
		MaxTools:           minInt(orInt(c.MaxTools, defaultMaxTools), hardMaxTools),
		MaxToolIterations:  orInt(c.MaxToolIterations, defaultMaxToolIters),
		ToolResultMaxChars: orInt(c.ToolResultMaxChars, defaultToolResChars),

		MaxConcurrentCalls:     orInt(c.MaxConcurrentCalls, defaultConcurrency),
		MaxCallsPerUser:        orInt(c.MaxCallsPerUser, defaultPerUser),
		MaxDurationSeconds:     orInt(c.MaxDurationSeconds, defaultDurationS),
		MaxToolCalls:           orInt(c.MaxToolCalls, defaultToolCallCap),
		MaxCostUSD:             c.MaxCostUSD,
		CostUSDPer1KTokens:     c.CostUSDPer1KTokens,
		SilenceTimeoutSeconds:  orInt(c.SilenceTimeoutSeconds, defaultSilenceS),
		HoldPromptAfterSeconds: orInt(c.HoldPromptAfterSeconds, defaultHoldPromptS),

		CaptureRate: orInt(c.CaptureRate, defaultCaptureRate),
		SampleRate:  orInt(c.SampleRate, defaultSampleRate),

		VadThreshold:       orInt(c.VadThreshold, defaultVadThreshold),
		MinSpeechMS:        orInt(c.MinSpeechMS, defaultMinSpeechMS),
		MinSilenceMS:       orInt(c.MinSilenceMS, defaultMinSilenceMS),
		AuthTimeoutSeconds: orInt(c.AuthTimeoutSeconds, defaultAuthTimeoutS),

		Greeting:         orText(c.Greeting, defaultGreeting),
		HoldPrompt:       orText(c.HoldPrompt, defaultHoldPrompt),
		SilenceWarning:   orText(c.SilenceWarning, defaultSilenceWarn),
		DurationWarning:  orText(c.DurationWarning, defaultDurationWarn),
		CostWarning:      orText(c.CostWarning, defaultCostWarn),
		ToolLimitWarning: orText(c.ToolLimitWarning, defaultToolLimitWarn),
		ErrorPrompt:      orText(c.ErrorPrompt, defaultErrorPrompt),
		Farewell:         orText(c.Farewell, defaultFarewell),

		MetricsToken: strings.TrimSpace(c.MetricsToken),
		MetricsKeep:  orInt(c.MetricsKeep, defaultMetricsKeep),

		Language: orText(c.Language, defaultLanguage),
		Voice:    orText(c.Voice, defaultVoiceName),
	}
	if c.Temperature > 0 && c.Temperature <= 2 {
		w.Temperature = c.Temperature
	}
	if w.MaxDurationSeconds < 1 {
		w.MaxDurationSeconds = defaultDurationS
	}
	return w
}

// withDefaults is the package-internal alias used by the channel and tests.
func withDefaults(c config.VoiceWebConfig) WebSettings { return ResolveWebSettings(c) }
