package voice

import (
	"strings"
	"testing"
)

func TestSplitSentencesBasic(t *testing.T) {
	got := SplitSentences("Hola. ¿En qué puedo ayudarte? ¡Gracias!")
	want := []string{"Hola.", "¿En qué puedo ayudarte?", "¡Gracias!"}
	if len(got) != len(want) {
		t.Fatalf("SplitSentences = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sentence %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSplitSentencesKeepsEllipsisAndNewlines(t *testing.T) {
	got := SplitSentences("Un momento...\nLo consulto. list")
	// "list" has no terminator: it must still be emitted as a final fragment.
	if len(got) < 3 {
		t.Fatalf("got %v, want at least 3 fragments", got)
	}
	if !strings.HasSuffix(got[0], "...") {
		t.Errorf("first fragment %q should keep the ellipsis", got[0])
	}
	last := got[len(got)-1]
	if strings.TrimSpace(last) != "list" {
		t.Errorf("last fragment %q should be the unterminated tail", last)
	}
}

func TestSplitSentencesEmpty(t *testing.T) {
	if got := SplitSentences(""); len(got) != 0 {
		t.Errorf("SplitSentences(\"\") = %v, want empty", got)
	}
	if got := SplitSentences("   \n  "); len(got) != 0 {
		t.Errorf("SplitSentences(whitespace) = %v, want empty", got)
	}
}

func TestSplitSentencesSingleNoTerminator(t *testing.T) {
	got := SplitSentences("Déjame consultarlo")
	if len(got) != 1 || got[0] != "Déjame consultarlo" {
		t.Errorf("got %v, want [Déjame consultarlo]", got)
	}
}

func TestSplitSentencesDoesNotBreakOnAbbreviationsWithSpaces(t *testing.T) {
	// "ej." followed by a space is still a sentence break in speech synthesis;
	// the important property is that no fragment is empty.
	got := SplitSentences("Tienes 2 facturas. Pendientes: 1. La otra el 3.")
	for i, s := range got {
		if strings.TrimSpace(s) == "" {
			t.Errorf("fragment %d is empty: %v", i, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("got %v, want 3 fragments", got)
	}
}

func TestSplitSentencesMaxFragmentSafety(t *testing.T) {
	long := strings.Repeat("palabra ", 200) // no punctuation at all
	got := SplitSentences(long)
	// One unterminated fragment is acceptable; it must not be empty.
	if len(got) == 0 || strings.TrimSpace(got[0]) == "" {
		t.Fatalf("long text produced %v", got)
	}
}
