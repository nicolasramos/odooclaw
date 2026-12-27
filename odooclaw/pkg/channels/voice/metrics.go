package voice

import (
	"math"
	"sync"
)

// CallMetrics holds the per-call latency and cost record required by spec D2:
// "El gateway registra por llamada los tiempos de fin de audio, transcripción,
// LLM y primer audio" and the p50/p95 report.
type CallMetrics struct {
	CallID  string
	Caller  string
	Outcome string

	Turns     int
	ToolCalls int
	CostUSD   float64

	// GreetingMS is the time from call answer (WebSocket accept) to the first
	// outbound audio sample reaching the caller.
	GreetingMS float64

	// TurnLatency holds one entry per answered turn: caller speech end ->
	// first response audio.
	TurnLatency []float64

	// TurnStages breaks each turn down by the latency markers required by
	// spec A14: speech_end -> stt_done -> llm_done -> first_audio_out.
	TurnStages []TurnStages

	// BargeIns counts the interrupts the caller used during the call.
	BargeIns int

	DurationS float64
}

// TurnStages holds the per-turn latency breakdown in milliseconds.
type TurnStages struct {
	STTMS   float64 // speech end -> transcription done
	LLMS    float64 // inbound publish -> response arrival (LLM + tools)
	TotalMS float64 // speech end -> first response audio out
}

// MetricsReport is the p50/p95 summary over the retained calls (spec D2:
// "El informe da p50/p95 de las últimas N llamadas").
type MetricsReport struct {
	Calls int
	Turns int

	GreetingP50MS float64
	GreetingP95MS float64
	TurnP50MS     float64
	TurnP95MS     float64

	AvgCostUSD float64
	Outcomes   map[string]int
}

// MetricsStore keeps the last N call metrics in memory. It is intentionally
// small and dependency-free: the durable record lives in Odoo (odooclaw.call);
// this store powers the /voice/metrics report and per-call logs.
type MetricsStore struct {
	mu      sync.Mutex
	keep    int
	records []CallMetrics
}

// NewMetricsStore creates a store retaining the last keep calls (keep <= 0
// defaults to 100).
func NewMetricsStore(keep int) *MetricsStore {
	if keep <= 0 {
		keep = 100
	}
	return &MetricsStore{keep: keep}
}

// Add records one finished call, evicting the oldest when over capacity.
func (m *MetricsStore) Add(r CallMetrics) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = append(m.records, r)
	if len(m.records) > m.keep {
		m.records = m.records[len(m.records)-m.keep:]
	}
}

// Snapshot returns a copy of the retained records, oldest first.
func (m *MetricsStore) Snapshot() []CallMetrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]CallMetrics, len(m.records))
	copy(out, m.records)
	return out
}

// Report computes the p50/p95 summary over retained calls. Percentiles use
// the nearest-rank method (index = ceil(p*n)-1 on the sorted sample).
func (m *MetricsStore) Report() MetricsReport {
	m.mu.Lock()
	records := make([]CallMetrics, len(m.records))
	copy(records, m.records)
	m.mu.Unlock()

	rep := MetricsReport{Outcomes: map[string]int{}}
	if len(records) == 0 {
		return rep
	}

	greetings := make([]float64, 0, len(records))
	turns := make([]float64, 0)
	var costSum float64
	for _, r := range records {
		rep.Calls++
		rep.Turns += r.Turns
		costSum += r.CostUSD
		if r.Outcome != "" {
			rep.Outcomes[r.Outcome]++
		}
		if r.GreetingMS > 0 {
			greetings = append(greetings, r.GreetingMS)
		}
		turns = append(turns, r.TurnLatency...)
	}
	rep.GreetingP50MS = percentile(greetings, 0.50)
	rep.GreetingP95MS = percentile(greetings, 0.95)
	rep.TurnP50MS = percentile(turns, 0.50)
	rep.TurnP95MS = percentile(turns, 0.95)
	rep.AvgCostUSD = costSum / float64(len(records))
	return rep
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]float64, len(values))
	copy(sorted, values)
	// insertion sort: samples are few (<= a few hundred)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
