// Package voice implements the real-time voice call channel for OdooClaw
// (NRA-6794, spec F1): an inbound telephone channel that streams audio over a
// bidirectional WebSocket (Twilio Media Streams protocol), transcribes each
// caller turn with the configured STT endpoint, feeds the transcript to the
// regular agent bus (same tools and gates as chat), and synthesizes the
// response back as mu-law audio.
//
// Codec notes: G.711 mu-law decode is exact against the reference
// implementation (cross-checked with Python's audioop for all 256 codes).
// Encode picks the nearest representable level, which differs from audioop on
// ~1.5% of samples only by one quantization step (tie-breaks); the round-trip
// error stays below 644 on the full 16-bit range.
package voice

import (
	"math"
)

// decodeTable[c] is the 16-bit PCM value of mu-law code c.
var decodeTable [256]int16

// encodeLevel pairs a representable level with its mu-law code, kept sorted
// by level for nearest-level search on encode.
type encodeLevel struct {
	level int32
	code  byte
}

var (
	posLevels []encodeLevel // levels >= 0, ascending
	negLevels []encodeLevel // levels < 0, ascending
)

func init() {
	for c := 0; c < 256; c++ {
		decodeTable[c] = ulawDecode(byte(c))
		// Classify by the SIGN BIT of the inverted code, not by the decoded
		// value: code 0x7F decodes to 0 but belongs to the negative class
		// (negative zero), and 0xFF is the positive silence code G.711 uses
		// for actual silence. Keeping them apart makes encode(0) == 0xFF.
		l := encodeLevel{level: int32(decodeTable[c]), code: byte(c)}
		if (^byte(c))&0x80 == 0 {
			posLevels = append(posLevels, l)
		} else {
			negLevels = append(negLevels, l)
		}
	}
	// Codes are generated in code order; levels are monotonic within each
	// sign class, but sort defensively so the binary search is always valid.
	sortLevels(posLevels)
	sortLevels(negLevels)
}

func sortLevels(ls []encodeLevel) {
	for i := 1; i < len(ls); i++ {
		for j := i; j > 0 && ls[j].level < ls[j-1].level; j-- {
			ls[j], ls[j-1] = ls[j-1], ls[j]
		}
	}
}

// ulawDecode implements the ITU G.711 mu-law decoder:
// t = ~code; sign = t&0x80; exponent = (t>>4)&7; mantissa = t&0xF;
// level = ((2*mantissa + 33) << exponent) - 33; pcm = level * 4.
//
// All arithmetic is int: byte math would truncate the segment shift mod 256.
func ulawDecode(c byte) int16 {
	t := int(^c) & 0xFF
	sign := t & 0x80
	exponent := (t >> 4) & 0x07
	mantissa := t & 0x0F
	level := ((2*mantissa + 33) << exponent) - 33
	v := level * 4
	if sign != 0 {
		v = -v
	}
	return int16(v)
}

// ULawToPCM decodes G.711 mu-law bytes (8 kHz telephony audio) to 16-bit PCM.
func ULawToPCM(ulaw []byte) []int16 {
	if len(ulaw) == 0 {
		return nil
	}
	out := make([]int16, len(ulaw))
	for i, b := range ulaw {
		out[i] = decodeTable[b]
	}
	return out
}

// PCMToULaw encodes 16-bit PCM samples to G.711 mu-law bytes.
func PCMToULaw(pcm []int16) []byte {
	if len(pcm) == 0 {
		return nil
	}
	out := make([]byte, len(pcm))
	for i, s := range pcm {
		out[i] = encodeSample(s)
	}
	return out
}

func encodeSample(sample int16) byte {
	x := int32(sample)
	if x < 0 {
		return nearestLevel(negLevels, x)
	}
	return nearestLevel(posLevels, x)
}

// nearestLevel binary-searches the sorted level list and returns the code of
// the closest representable level (ties resolve to the lower level).
func nearestLevel(levels []encodeLevel, x int32) byte {
	if len(levels) == 0 {
		return 0xFF // silence code as a safe fallback
	}
	lo, hi := 0, len(levels)
	for lo < hi {
		mid := (lo + hi) / 2
		if levels[mid].level < x {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return levels[0].code
	}
	dLo := abs32(levels[lo-1].level - x)
	if lo == len(levels) {
		return levels[lo-1].code
	}
	dHi := abs32(levels[lo].level - x)
	if dLo <= dHi {
		return levels[lo-1].code
	}
	return levels[lo].code
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// Resample converts PCM between sample rates. Upsampling uses linear
// interpolation; downsampling uses a box (moving-average) window, which
// suppresses aliasing for the integer decimation factors telephony audio
// needs (8k<->16k, 24k->8k).
func Resample(pcm []int16, srcRate, dstRate int) []int16 {
	if len(pcm) == 0 || srcRate <= 0 || dstRate <= 0 {
		return nil
	}
	if srcRate == dstRate {
		out := make([]int16, len(pcm))
		copy(out, pcm)
		return out
	}
	if dstRate > srcRate {
		return resampleUp(pcm, srcRate, dstRate)
	}
	return resampleDown(pcm, srcRate, dstRate)
}

func resampleUp(pcm []int16, srcRate, dstRate int) []int16 {
	outLen := int(math.Ceil(float64(len(pcm)) * float64(dstRate) / float64(srcRate)))
	if outLen <= 0 {
		return nil
	}
	out := make([]int16, outLen)
	step := float64(srcRate) / float64(dstRate)
	for i := 0; i < outLen; i++ {
		pos := float64(i) * step
		i0 := int(pos)
		frac := pos - float64(i0)
		if i0 >= len(pcm)-1 {
			out[i] = pcm[len(pcm)-1]
			continue
		}
		a := float64(pcm[i0])
		b := float64(pcm[i0+1])
		out[i] = int16(math.Round(a + (b-a)*frac))
	}
	return out
}

func resampleDown(pcm []int16, srcRate, dstRate int) []int16 {
	factor := float64(srcRate) / float64(dstRate)
	outLen := int(math.Floor(float64(len(pcm)) / factor))
	if outLen <= 0 {
		return nil
	}
	out := make([]int16, outLen)
	for i := 0; i < outLen; i++ {
		start := int(float64(i) * factor)
		end := int(float64(i+1) * factor)
		if start >= len(pcm) {
			start = len(pcm) - 1
		}
		if end > len(pcm) {
			end = len(pcm)
		}
		if end <= start {
			out[i] = pcm[start]
			continue
		}
		var sum int64
		for j := start; j < end; j++ {
			sum += int64(pcm[j])
		}
		out[i] = int16(sum / int64(end-start))
	}
	return out
}
