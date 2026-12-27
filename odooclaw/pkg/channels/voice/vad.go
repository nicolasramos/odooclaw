package voice

import "math"

// TurnDetector is an energy-based voice activity detector with end-of-turn
// detection (spec D2): a turn ends after sustained silence (>= minSilenceMS)
// following speech of at least minSpeechMS. Detection runs in the gateway on
// decoded PCM frames; no model is involved.
//
// All parameters are configurable (voice.call config block). The defaults from
// the spec are minSpeechMS=400 and minSilenceMS=700 — measured on 2026-12-13
// (Conduit): with min_speech_ms 700 a short "¿Me oyes?" of 608-672 ms was
// lost; 400-500 ms captures it.
type TurnDetector struct {
	sampleRate   int
	rmsThreshold float64
	minSpeechMS  float64
	minSilenceMS float64

	speechMS  float64 // accrued speech in the current utterance
	silenceMS float64 // accrued silence since the last speech frame
	inSpeech  bool
}

// NewTurnDetector builds a detector. sampleRate is the PCM rate the frames are
// encoded at (16000 after upsampling from telephony 8 kHz). rmsThreshold is
// the RMS level (16-bit scale) above which a frame counts as speech.
func NewTurnDetector(sampleRate, rmsThreshold, minSpeechMS, minSilenceMS int) *TurnDetector {
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	if rmsThreshold <= 0 {
		rmsThreshold = 500
	}
	if minSpeechMS <= 0 {
		minSpeechMS = 400
	}
	if minSilenceMS <= 0 {
		minSilenceMS = 700
	}
	return &TurnDetector{
		sampleRate:   sampleRate,
		rmsThreshold: float64(rmsThreshold),
		minSpeechMS:  float64(minSpeechMS),
		minSilenceMS: float64(minSilenceMS),
	}
}

// Feed pushes one PCM frame and reports whether a complete turn just ended
// (speech >= minSpeechMS followed by silence >= minSilenceMS). When it returns
// true the caller must also discard its buffered audio and call Reset before
// continuing.
func (d *TurnDetector) Feed(frame []int16) bool {
	if len(frame) == 0 {
		return false
	}
	frameMS := float64(len(frame)) * 1000 / float64(d.sampleRate)

	if frameRMS(frame) >= d.rmsThreshold {
		d.speechMS += frameMS
		d.silenceMS = 0
		d.inSpeech = true
		return false
	}

	if !d.inSpeech {
		// Nothing accrued yet: plain silence is not a turn.
		return false
	}
	d.silenceMS += frameMS
	if d.speechMS >= d.minSpeechMS && d.silenceMS >= d.minSilenceMS {
		d.Reset()
		return true
	}
	return false
}

// InSpeech reports whether the detector is currently accumulating speech.
func (d *TurnDetector) InSpeech() bool { return d.inSpeech }

// Reset clears all accrued state (after a completed turn, or when audio is
// discarded — e.g. half-duplex during agent playback).
func (d *TurnDetector) Reset() {
	d.speechMS = 0
	d.silenceMS = 0
	d.inSpeech = false
}

func frameRMS(frame []int16) float64 {
	var sum float64
	for _, s := range frame {
		f := float64(s)
		sum += f * f
	}
	return math.Sqrt(sum / float64(len(frame)))
}
