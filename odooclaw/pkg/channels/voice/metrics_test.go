package voice

import (
	"math"
	"testing"
)

func TestMetricsReportPercentiles(t *testing.T) {
	store := NewMetricsStore(100)
	// Greeting latencies 100..1000 ms (10 calls), turn latency 250 ms each.
	for i := 1; i <= 10; i++ {
		store.Add(CallMetrics{
			CallID:      string(rune('A' + i)),
			Caller:      "+34600000000",
			Outcome:     "completed",
			Turns:       1,
			ToolCalls:   i,
			CostUSD:     0.01,
			GreetingMS:  float64(i * 100),
			TurnLatency: []float64{250},
		})
	}
	rep := store.Report()
	if rep.Calls != 10 {
		t.Fatalf("Calls = %d, want 10", rep.Calls)
	}
	if rep.Turns != 10 {
		t.Fatalf("Turns = %d, want 10", rep.Turns)
	}
	// Nearest-rank percentiles over 100..1000: p50 = 500, p95 = 1000 (ceil(0.95*10)=10th).
	if math.Abs(rep.GreetingP50MS-500) > 1 {
		t.Errorf("GreetingP50 = %v, want ~500", rep.GreetingP50MS)
	}
	if math.Abs(rep.GreetingP95MS-1000) > 1 {
		t.Errorf("GreetingP95 = %v, want ~1000", rep.GreetingP95MS)
	}
	if math.Abs(rep.TurnP50MS-250) > 1 || math.Abs(rep.TurnP95MS-250) > 1 {
		t.Errorf("Turn percentiles = %v/%v, want 250/250", rep.TurnP50MS, rep.TurnP95MS)
	}
	if math.Abs(rep.AvgCostUSD-0.01) > 1e-9 {
		t.Errorf("AvgCost = %v, want 0.01", rep.AvgCostUSD)
	}
	if rep.Outcomes["completed"] != 10 {
		t.Errorf("Outcomes = %v, want completed:10", rep.Outcomes)
	}
}

func TestMetricsReportEmpty(t *testing.T) {
	store := NewMetricsStore(10)
	rep := store.Report()
	if rep.Calls != 0 || rep.Turns != 0 {
		t.Fatalf("empty report = %+v", rep)
	}
	if rep.GreetingP50MS != 0 || rep.TurnP95MS != 0 {
		t.Errorf("empty report percentiles nonzero: %+v", rep)
	}
}

func TestMetricsStoreKeepsLastN(t *testing.T) {
	store := NewMetricsStore(3)
	for i := 0; i < 10; i++ {
		store.Add(CallMetrics{CallID: string(rune('0' + i)), Outcome: "completed", GreetingMS: float64(i)})
	}
	snap := store.Snapshot()
	if len(snap) != 3 {
		t.Fatalf("Snapshot len = %d, want 3", len(snap))
	}
	// Keeps the most recent entries (7, 8, 9).
	if snap[0].CallID != "7" || snap[2].CallID != "9" {
		t.Errorf("Snapshot = %v, want last 3 (7,8,9)", []string{snap[0].CallID, snap[1].CallID, snap[2].CallID})
	}
}

func TestMetricsStoreConcurrentAdd(t *testing.T) {
	store := NewMetricsStore(1000)
	done := make(chan struct{})
	for g := 0; g < 8; g++ {
		go func(g int) {
			for i := 0; i < 50; i++ {
				store.Add(CallMetrics{CallID: "x", Outcome: "completed", GreetingMS: 100})
			}
			done <- struct{}{}
		}(g)
	}
	for g := 0; g < 8; g++ {
		<-done
	}
	if rep := store.Report(); rep.Calls != 400 {
		t.Errorf("Calls = %d, want 400", rep.Calls)
	}
}
