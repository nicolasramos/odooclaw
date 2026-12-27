package voice

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
)

// ParseWAV extracts 16-bit PCM samples and the sample rate from a RIFF/WAVE
// container. Only PCM (format 1) at 16 bits is supported — what the local
// TTS/STT servers emit. Multi-channel input uses the first channel.
func ParseWAV(data []byte) ([]int16, int, error) {
	if len(data) < 44 {
		return nil, 0, errors.New("wav: input too short")
	}
	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, errors.New("wav: not a RIFF/WAVE container")
	}

	var (
		sampleRate int
		channels   int
		bitsPer    int
		pcmFormat  int
		haveFmt    bool
		audio      []byte
	)

	// Walk chunks starting after the "WAVE" identifier.
	pos := 12
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		body := pos + 8
		if body+size > len(data) {
			break // truncated chunk: stop, keep what we have
		}
		switch id {
		case "fmt ":
			if size >= 16 {
				pcmFormat = int(binary.LittleEndian.Uint16(data[body : body+2]))
				channels = int(binary.LittleEndian.Uint16(data[body+2 : body+4]))
				sampleRate = int(binary.LittleEndian.Uint32(data[body+4 : body+8]))
				bitsPer = int(binary.LittleEndian.Uint16(data[body+14 : body+16]))
				haveFmt = true
			}
		case "data":
			audio = data[body : body+size]
		}
		pos = body + size
		if pos%2 == 1 {
			pos++ // chunks are word-aligned
		}
	}

	if !haveFmt {
		return nil, 0, errors.New("wav: missing fmt chunk")
	}
	if pcmFormat != 1 {
		return nil, 0, fmt.Errorf("wav: unsupported format %d (only PCM)", pcmFormat)
	}
	if bitsPer != 16 {
		return nil, 0, fmt.Errorf("wav: unsupported bit depth %d (only 16)", bitsPer)
	}
	if channels < 1 {
		return nil, 0, errors.New("wav: invalid channel count")
	}

	sampleCount := len(audio) / 2
	if channels > 1 {
		sampleCount /= channels
	}
	out := make([]int16, 0, sampleCount)
	for i := 0; i < sampleCount; i++ {
		off := (i*channels + 0) * 2 // first channel
		out = append(out, int16(binary.LittleEndian.Uint16(audio[off:off+2])))
	}
	return out, sampleRate, nil
}

// WriteWAV writes mono 16-bit PCM samples to a WAV file at the given rate.
// The STT path uses it to hand turn audio to the transcriber endpoint.
func WriteWAV(path string, pcm []int16, sampleRate int) error {
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	dataLen := len(pcm) * 2
	buf := make([]byte, 0, 44+dataLen)
	buf = append(buf, "RIFF"...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(36+dataLen))
	buf = append(buf, "WAVE"...)
	buf = append(buf, "fmt "...)
	buf = binary.LittleEndian.AppendUint32(buf, 16)
	buf = binary.LittleEndian.AppendUint16(buf, 1) // PCM
	buf = binary.LittleEndian.AppendUint16(buf, 1) // mono
	buf = binary.LittleEndian.AppendUint32(buf, uint32(sampleRate))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(sampleRate*2)) // byte rate
	buf = binary.LittleEndian.AppendUint16(buf, 2)                    // block align
	buf = binary.LittleEndian.AppendUint16(buf, 16)                   // bits
	buf = append(buf, "data"...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(dataLen))
	for _, s := range pcm {
		buf = binary.LittleEndian.AppendUint16(buf, uint16(s))
	}
	return os.WriteFile(path, buf, 0o600)
}
