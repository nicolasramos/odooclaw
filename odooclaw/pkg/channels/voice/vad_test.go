package voice

import (
	"testing"
)

// frame builds a frame of `n` samples at the given amplitude (RMS-driven VAD).
func frame(n int, amp int16) []int16 {
	f := make([]int16, n)
	for i := range f {
		// Alternate sign so the RMS is |amp| / sqrt(2)-ish; amplitude alone
		// drives the threshold check.
		if i%2 == 0 {
			f[i] = amp
		} else {
			f[i] = -amp
		}
	}
	return f
}

func silence(n int) []int16 { return make([]int16, n) }

const (
	testSampleRate = 16000
	// 20 ms frames.
	frameSamples = testSampleRate * 20 / 1000 // 320
	loudAmp      = 8000
	quietAmp     = 30
	rmsThreshold = 500
	minSpeechMS  = 400
	minSilenceMS = 700
)

func newTestDetector() *TurnDetector {
	return NewTurnDetector(testSampleRate, rmsThreshold, minSpeechMS, minSilenceMS)
}

// TestTurnDetectorPureSilenceNeverTurns: silence alone is not a turn.
func TestTurnDetectorPureSilenceNeverTurns(t *testing.T) {
	d := newTestDetector()
	for i := 0; i < 200; i++ { // 4 s of silence
		if d.Feed(silence(frameSamples)) {
			t.Fatal("silence reported a turn end")
		}
	}
}

// TestTurnDetectorSpeechThenSilenceEndsTurn is the core contract of D2:
// speech >= 400 ms followed by sustained silence >= 700 ms ends the turn.
func TestTurnDetectorSpeechThenSilenceEndsTurn(t *testing.T) {
	d := newTestDetector()
	// 500 ms of speech (25 frames of 20 ms).
	for i := 0; i < 25; i++ {
		if d.Feed(frame(frameSamples, loudAmp)) {
			t.Fatal("turn ended during speech")
		}
	}
	if !d.InSpeech() {
		t.Fatal("detector should be in speech after loud frames")
	}
	// 600 ms of silence: not enough yet (< 700 ms).
	ended := false
	for i := 0; i < 30; i++ {
		if d.Feed(silence(frameSamples)) {
			ended = true
			break
		}
	}
	if ended {
		t.Fatal("turn ended after only 600 ms of silence, want >= 700 ms")
	}
	// 200 ms more silence crosses the 700 ms mark.
	for i := 0; i < 10; i++ {
		if d.Feed(silence(frameSamples)) {
			return // turn ended as expected
		}
	}
	t.Fatal("turn never ended after 800 ms of silence")
}

// TestTurnDetectorShortQuestionCaptured covers acceptance criterion 5: a
// short "¿me oyes?" (~600 ms of speech) must still produce a turn.
func TestTurnDetectorShortQuestionCaptured(t *testing.T) {
	d := newTestDetector()
	// 600 ms of speech (>= 400 ms minimum).
	for i := 0; i < 30; i++ {
		d.Feed(frame(frameSamples, loudAmp))
	}
	// 700 ms of silence (35 frames).
	for i := 0; i < 35; i++ {
		if d.Feed(silence(frameSamples)) {
			return
		}
	}
	t.Fatal("600 ms question + 700 ms silence did not end a turn")
}

// TestTurnDetectorBlipBelowMinSpeechIsIgnored: a 200 ms noise blip followed
// by silence must NOT trigger transcription (min speech is 400 ms).
func TestTurnDetectorBlipBelowMinSpeechIsIgnored(t *testing.T) {
	d := newTestDetector()
	for i := 0; i < 10; i++ { // 200 ms blip
		d.Feed(frame(frameSamples, loudAmp))
	}
	for i := 0; i < 100; i++ { // 2 s of silence
		if d.Feed(silence(frameSamples)) {
			t.Fatal("200 ms blip + silence reported a turn; below min speech")
		}
	}
}

// TestTurnDetectorQuietNoiseBelowThresholdIsSilence: audio under the RMS
// threshold never counts as speech.
func TestTurnDetectorQuietNoiseBelowThresholdIsSilence(t *testing.T) {
	d := newTestDetector()
	for i := 0; i < 100; i++ {
		if d.Feed(frame(frameSamples, quietAmp)) {
			t.Fatal("quiet noise reported a turn end")
		}
		if d.InSpeech() {
			t.Fatal("quiet noise marked as speech")
		}
	}
}

// TestTurnDetectorResetClearsState: after Reset, pending speech/silence is
// gone (used on half-duplex discard and after each turn).
func TestTurnDetectorResetClearsState(t *testing.T) {
	d := newTestDetector()
	for i := 0; i < 25; i++ {
		d.Feed(frame(frameSamples, loudAmp))
	}
	if !d.InSpeech() {
		t.Fatal("expected in-speech state")
	}
	d.Reset()
	if d.InSpeech() {
		t.Fatal("Reset did not clear speech state")
	}
	// After reset, 600 ms of silence must not end a turn (no speech accrued).
	for i := 0; i < 30; i++ {
		if d.Feed(silence(frameSamples)) {
			t.Fatal("silence after Reset reported a turn")
		}
	}
}

// TestTurnDetectorCustomParamsAreHonored proves the parameters are
// configurable (D2: "Parámetros configurables").
func TestTurnDetectorCustomParamsAreHonored(t *testing.T) {
	// min silence 300 ms instead of 700.
	d := NewTurnDetector(testSampleRate, rmsThreshold, minSpeechMS, 300)
	for i := 0; i < 25; i++ {
		d.Feed(frame(frameSamples, loudAmp))
	}
	for i := 0; i < 15; i++ { // 300 ms
		if d.Feed(silence(frameSamples)) {
			return
		}
	}
	t.Fatal("custom 300 ms silence threshold not honored")
}
