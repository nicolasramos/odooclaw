package voice

import (
	"strings"
)

// SplitSentences splits agent text into speakable fragments for per-sentence
// TTS (spec D2: "troceado en frases ... enviando cada frase en cuanto está").
//
// Rules: a fragment ends after a run of terminators (. ! ? …) when followed by
// a space, newline or end of text. Unterminated tails are emitted as a final
// fragment. Empty fragments are never produced.
func SplitSentences(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	runes := []rune(trimmed)
	var (
		fragments []string
		start     int
	)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if !isTerminator(r) {
			continue
		}
		// Consume the whole terminator run ("...", "?!").
		j := i
		for j+1 < len(runes) && isTerminator(runes[j+1]) {
			j++
		}
		// Only break at a boundary: whitespace, newline or end of text.
		if j+1 < len(runes) && !isBoundary(runes[j+1]) {
			i = j
			continue
		}
		frag := strings.TrimSpace(string(runes[start : j+1]))
		if frag != "" {
			fragments = append(fragments, frag)
		}
		start = j + 1
		i = j
	}
	if start < len(runes) {
		frag := strings.TrimSpace(string(runes[start:]))
		if frag != "" {
			fragments = append(fragments, frag)
		}
	}
	return fragments
}

func isTerminator(r rune) bool {
	switch r {
	case '.', '!', '?', '…':
		return true
	}
	return false
}

func isBoundary(r rune) bool {
	return r == ' ' || r == '\n' || r == '\t' || r == '\r'
}
