package agent

import (
	"fmt"
	"regexp"
	"strings"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
)

// The learned-skill tools are cheap to keep in the prompt and expensive to
// lose: without them the model invents slugs or never records what it learned.
// This file holds the two halves of that reinforcement: intent detection on
// the user message and the per-turn instruction that tells the model to write
// the procedure down. The tool side lives in tool_selection.go.

// skillLearningIntentPatterns match a message that asks the agent to remember
// a procedure. They run on the accent-stripped lowercase form, so "aprende"
// and "APRÉNDE" both match; \b keeps "guardarropa" from looking like "guarda".
var skillLearningIntentPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\baprend`),                    // aprende, aprender, aprendido
	regexp.MustCompile(`\bguarda(?:r|lo|la)?\b`),      // guarda, guardar, guárdalo
	regexp.MustCompile(`\bcrea(?:r)?\s+(?:una?\s+)?(?:skill|habilidad)`),
	regexp.MustCompile(`\brecuerda\s+como\b`),         // recuerda cómo... (tilde stripped)
	regexp.MustCompile(`\bprocedimiento\b`),
	regexp.MustCompile(`\blearn\b`),                   // learn, learned
	regexp.MustCompile(`\bsave\s+(?:this|that|the)\b`),
	regexp.MustCompile(`\bskills?\b`),
	regexp.MustCompile(`\bplaybook\b`),
}

// DetectSkillLearningIntent reports whether the message asks the agent to
// learn or save a procedure. Detection is intentionally generous: a false
// positive only adds one tool to the short list, a false negative is the
// failure that left skills.sqlite empty.
func DetectSkillLearningIntent(message string) bool {
	normalized := normalizeIntentText(message)
	if normalized == "" {
		return false
	}
	for _, pattern := range skillLearningIntentPatterns {
		if pattern.MatchString(normalized) {
			return true
		}
	}
	return false
}

// normalizeIntentText lowercases and strips Spanish accents so the patterns
// only have to spell one form of each word.
func normalizeIntentText(message string) string {
	replacer := strings.NewReplacer(
		"á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n",
		"Á", "a", "É", "e", "Í", "i", "Ó", "o", "Ú", "u", "Ü", "u", "Ñ", "n",
	)
	return strings.ToLower(strings.TrimSpace(replacer.Replace(message)))
}

// skillsSteeringEnabled reports the effective switch: unset (nil) means on.
func (cb *ContextBuilder) skillsSteeringEnabled() bool {
	return cb.skillsSteering == nil || *cb.skillsSteering
}

// activeSkillSlugs returns the slugs of the active learned skills, in the
// store's order. A nil store or a read error yields no slugs.
func (cb *ContextBuilder) activeSkillSlugs() []string {
	if cb.skillStore == nil {
		return nil
	}
	skills, err := cb.skillStore.List(corememory.SkillStatusActive)
	if err != nil {
		return nil
	}
	slugs := make([]string, 0, len(skills))
	for _, skill := range skills {
		slugs = append(slugs, skill.Slug)
	}
	return slugs
}

// skillSteeringInstruction is the per-turn block appended to the dynamic part
// of the system prompt when the message shows learning intent. It names the
// exact slugs that exist so the model never has to guess one, and it forbids
// inventing tool names because the body it writes is later executed as a
// procedure.
func skillSteeringInstruction(activeSlugs []string) string {
	var b strings.Builder
	b.WriteString("## Learning intent — save the procedure\n")
	b.WriteString("The user asked you to learn a procedure and keep it. In this turn call skill_write with: ")
	b.WriteString("slug (lowercase letters, digits and dashes, e.g. 'odoo-invoice-rounding'), name, ")
	b.WriteString("description (60 characters max) and body (the full Markdown procedure: steps, gotchas, examples). ")
	b.WriteString("Write only tools and fields you used or verified in this session; do not invent tool names.\n")
	if len(activeSlugs) == 0 {
		b.WriteString("No learned skill exists yet: use a new slug.\n")
	} else {
		fmt.Fprintf(&b, "Existing slugs (use one of these if the procedure updates a skill, with skill_patch): %s.\n",
			strings.Join(activeSlugs, ", "))
	}
	return b.String()
}
