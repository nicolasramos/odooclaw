package voice

import "encoding/binary"

// PCM helpers for the web transport (spec D2): the browser captures and the
// gateway synthesizes little-endian signed 16-bit mono PCM. Binary WebSocket
// frames carry raw PCM without headers; the rates are declared in ready.

// parsePCM16LE decodes a binary frame into samples. Odd-length frames drop
// the trailing byte (a partial sample can never be played).
func parsePCM16LE(frame []byte) []int16 {
	n := len(frame) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(binary.LittleEndian.Uint16(frame[i*2:]))
	}
	return out
}

// encodePCM16LE serializes samples for a binary frame.
func encodePCM16LE(pcm []int16) []byte {
	out := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

// resampleLinear converts pcm from one rate to another with linear
// interpolation. TTS endpoints may answer at a rate other than the declared
// playback rate; the browser must play exactly the declared rate.
func resampleLinear(pcm []int16, fromRate, toRate int) []int16 {
	if len(pcm) == 0 || fromRate <= 0 || toRate <= 0 || fromRate == toRate {
		return pcm
	}
	ratio := float64(fromRate) / float64(toRate)
	outLen := int(float64(len(pcm)) / ratio)
	if outLen <= 0 {
		return nil
	}
	out := make([]int16, outLen)
	for i := 0; i < outLen; i++ {
		src := float64(i) * ratio
		idx := int(src)
		frac := src - float64(idx)
		var a, b float64
		if idx < len(pcm) {
			a = float64(pcm[idx])
		}
		if idx+1 < len(pcm) {
			b = float64(pcm[idx+1])
		}
		out[i] = int16(a + (b-a)*frac)
	}
	return out
}

// chunkSamples splits pcm into frames of at most chunkSize samples, used to
// stream audio in ~20 ms binary frames.
func chunkSamples(pcm []int16, chunkSize int) [][]int16 {
	if chunkSize <= 0 {
		chunkSize = len(pcm)
	}
	var out [][]int16
	for i := 0; i < len(pcm); i += chunkSize {
		end := i + chunkSize
		if end > len(pcm) {
			end = len(pcm)
		}
		out = append(out, pcm[i:end])
	}
	return out
}
