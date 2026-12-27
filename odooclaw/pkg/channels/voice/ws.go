package voice

// WebSocket protocol for the web voice channel (spec D3/D7).
//
// Client -> server:
//   - the FIRST message must be {"type":"auth","token":"v1..."} inside the
//     auth window; anything else (including binary audio) closes 1008.
//   - binary frames: PCM16-LE mono at the capture rate (20-40 ms each).
//   - {"type":"start"}      the browser is ready to capture.
//   - {"type":"interrupt"}  barge-in: stop speaking the current response.
//   - {"type":"end"}        the caller hangs up.
//
// Server -> client:
//   - {"type":"ready", call_id, sample_rate, capture_rate, voice, language}
//   - {"type":"state","state":"listening|thinking|speaking"}
//   - {"type":"transcript","role":"user|assistant","text":...}
//   - {"type":"warning","code":"duration_80|cost|tools"}
//   - {"type":"error","code":...}
//   - {"type":"closed","reason":...}
//   - binary frames: PCM16-LE mono at the declared sample rate.

// wsControl is a client control message.
type wsControl struct {
	Type  string `json:"type"`
	Token string `json:"token,omitempty"`
	Text  string `json:"text,omitempty"`
}

// wsEvent is a server control event.
type wsEvent struct {
	Type        string `json:"type"`
	Code        string `json:"code,omitempty"`
	Reason      string `json:"reason,omitempty"`
	State       string `json:"state,omitempty"`
	Role        string `json:"role,omitempty"`
	Text        string `json:"text,omitempty"`
	CallID      string `json:"call_id,omitempty"`
	SampleRate  int    `json:"sample_rate,omitempty"`
	CaptureRate int    `json:"capture_rate,omitempty"`
	Voice       string `json:"voice,omitempty"`
	Language    string `json:"language,omitempty"`
}

// Call states reported to the browser panel (spec D1).
const (
	StateListening = "listening"
	StateThinking  = "thinking"
	StateSpeaking  = "speaking"
)

// Warning event codes.
const (
	WarningDuration80 = "duration_80"
	WarningCost       = "cost"
	WarningTools      = "tools"
	WarningSilence    = "silence"
)

// Error event codes.
const (
	ErrCodeAuthTimeout = "auth_timeout"
	ErrCodeAuthReq     = "auth_required"
	ErrCodeSTT         = "stt_error"
	ErrCodeTTS         = "tts_error"
	ErrCodeInternal    = "internal_error"
)
