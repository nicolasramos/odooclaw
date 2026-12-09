package memory

import (
	"errors"
	"fmt"
	"strings"
)

// The promotion is the only path from a closed session to a learned skill. It
// writes proposed skills: nothing a session produced on its own ever reaches the
// prompt index without a deliberate promotion.
const (
	// PromotionActionWrite means a new skill was created.
	PromotionActionWrite = "skill_write"
	// PromotionActionPatch means an existing slug was versioned instead of
	// duplicated.
	PromotionActionPatch = "skill_patch"
	// PromotionActionNone means the close did not justify a skill.
	PromotionActionNone = "none"
	// PromotionActionSkipped means the slug exists and is live: patching it
	// would push unreviewed text into the prompt index, so nothing was written.
	PromotionActionSkipped = "skipped"

	// defaultPromotionSlug keeps a session without a usable subject
	// addressable instead of dropping the procedure.
	defaultPromotionSlug = "session-close"

	maxPromotionSlugLength = 64
)

// PromotionResult is what a promotion attempt reports. Action is one of the
// PromotionAction constants; Reason explains a skip or a dedupe.
type PromotionResult struct {
	Action  string `json:"action"`
	Slug    string `json:"slug,omitempty"`
	Status  string `json:"status,omitempty"`
	Version int    `json:"version,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// PromotionStore is the part of the learned-skill store the promoter needs.
type PromotionStore interface {
	Create(slug, name, description, body, status string) (*Skill, error)
	Update(slug string, patch SkillPatch) (*Skill, error)
	Get(slug string) (*Skill, error)
}

// SkillPromoter turns close records into proposed skills.
type SkillPromoter struct {
	store PromotionStore
}

// NewSkillPromoter wires the promoter to a learned-skill store.
func NewSkillPromoter(store PromotionStore) *SkillPromoter {
	return &SkillPromoter{store: store}
}

// PromoteSessionClose proposes a skill for a closed session.
//
// Four rules carry the acceptance criteria:
//   - no repeatable procedure, no skill: the store is not touched at all;
//   - a new slug is created with status proposed, so skill_list (active only)
//     does not show it;
//   - an existing slug that is out of the index (proposed or archived) is
//     patched, never duplicated; a patch keeps the status the skill already
//     has;
//   - an existing slug that is live (active) is left untouched: patching it
//     would push text nobody reviewed into the prompt index, so the close
//     reports a skip instead of writing.
func (p *SkillPromoter) PromoteSessionClose(c SessionClose) (PromotionResult, error) {
	if p == nil || p.store == nil {
		return PromotionResult{Action: PromotionActionNone, Reason: "no learned-skill store is wired"}, nil
	}
	if !c.RepeatableProcedure() {
		return PromotionResult{
			Action: PromotionActionNone,
			Reason: fmt.Sprintf("no repeatable procedure recorded: at least %d ordered steps are required", MinPromotionProcedureSteps),
		}, nil
	}

	slug, err := SkillSlugForSubject(c.Subject)
	if err != nil {
		return PromotionResult{}, err
	}
	name := promotionName(c.Subject)
	description := promotionDescription(c.Subject)
	body := PromotionBody(c)

	existing, err := p.store.Get(slug)
	switch {
	case err == nil:
		return p.patchExisting(slug, description, body, existing)
	case errors.Is(err, ErrSkillNotFound):
		created, err := p.store.Create(slug, name, description, body, SkillStatusProposed)
		if err != nil {
			// A concurrent writer won the race for this slug: fall through to
			// the patch path rather than losing the procedure.
			if errors.Is(err, ErrSkillExists) {
				current, getErr := p.store.Get(slug)
				if getErr != nil {
					return PromotionResult{}, getErr
				}
				return p.patchExisting(slug, description, body, current)
			}
			return PromotionResult{}, err
		}
		return PromotionResult{
			Action:  PromotionActionWrite,
			Slug:    created.Slug,
			Status:  created.Status,
			Version: created.Version,
		}, nil
	default:
		return PromotionResult{}, err
	}
}

func (p *SkillPromoter) patchExisting(slug, description, body string, existing *Skill) (PromotionResult, error) {
	if existing.Status == SkillStatusActive {
		// An active skill is part of the prompt index. Letting a session close
		// rewrite its body would push unreviewed text into every later run, so
		// the live skill is left exactly as it is and the close says so.
		return PromotionResult{
			Action:  PromotionActionSkipped,
			Slug:    slug,
			Status:  existing.Status,
			Version: existing.Version,
			Reason: fmt.Sprintf("slug %q already exists as an active skill, so it was left untouched: a close must not rewrite a live skill without review", slug),
		}, nil
	}

	updated, err := p.store.Update(slug, SkillPatch{Body: &body, Description: &description})
	if err != nil {
		return PromotionResult{}, err
	}
	reason := fmt.Sprintf("slug %q already existed, so the existing skill was versioned instead of duplicated", slug)
	reason += fmt.Sprintf("; it is %s, so the patch does not reach the prompt index", updated.Status)
	return PromotionResult{
		Action:  PromotionActionPatch,
		Slug:    updated.Slug,
		Status:  updated.Status,
		Version: updated.Version,
		Reason:  reason,
	}, nil
}

// SkillSlugForSubject derives the skill slug from the session subject:
// lowercase ASCII alphanumerics and dashes, the only shape the store accepts.
func SkillSlugForSubject(subject string) (string, error) {
	slug := slugifySubject(subject)
	if slug == "" {
		slug = defaultPromotionSlug
	}
	validated, err := ValidateSkillSlug(slug)
	if err != nil {
		return "", fmt.Errorf("derive a skill slug from subject %q: %w", subject, err)
	}
	return validated, nil
}

// slugifySubject folds accents, drops everything that is not a letter or a
// digit and collapses the separators into single dashes.
func slugifySubject(subject string) string {
	trimmed := strings.TrimSpace(subject)
	if trimmed == "" {
		return ""
	}

	var b strings.Builder
	lastWasDash := true
	for _, r := range strings.ToLower(stripAccents(trimmed)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastWasDash = false
		default:
			if !lastWasDash && b.Len() < maxPromotionSlugLength {
				b.WriteByte('-')
			}
			lastWasDash = true
		}
		if b.Len() >= maxPromotionSlugLength {
			break
		}
	}

	slug := strings.Trim(b.String(), "-")
	// A slug shorter than three characters cannot satisfy the store rule, and a
	// truncated tail can end in a dash.
	if len(slug) < 3 {
		return ""
	}
	return slug
}

// stripAccents folds the Latin accents this product's subjects actually carry
// (Spanish and Catalan) so "Creación" and "Creacion" dedupe to one slug.
func stripAccents(value string) string {
	replacer := strings.NewReplacer(
		"á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n",
		"à", "a", "è", "e", "ì", "i", "ò", "o", "ç", "c", "l·l", "ll",
		"Á", "a", "É", "e", "Í", "i", "Ó", "o", "Ú", "u", "Ü", "u", "Ñ", "n",
	)
	return replacer.Replace(value)
}

// promotionName is the human-readable skill name.
func promotionName(subject string) string {
	if trimmed := strings.TrimSpace(subject); trimmed != "" {
		return trimmed
	}
	return "Session close procedure"
}

// promotionDescription is the one line the index would show, capped at the
// store's limit.
func promotionDescription(subject string) string {
	name := strings.Join(strings.Fields(promotionName(subject)), " ")
	runes := []rune(name)
	if len(runes) > maxSkillDescriptionLength {
		runes = runes[:maxSkillDescriptionLength-1]
		return strings.TrimSpace(string(runes)) + "…"
	}
	if strings.TrimSpace(string(runes)) == "" {
		return "Procedure learned from a closed session"
	}
	return string(runes)
}

// PromotionBody renders the Markdown body of a promoted skill out of the close
// record. The body is what a later run executes, so it repeats the procedure
// verbatim instead of summarising it again.
func PromotionBody(c SessionClose) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", promotionName(c.Subject))
	b.WriteString("Promoted automatically from a closed session. Every step below was executed in that session; ")
	b.WriteString("check it against the current configuration before promoting this skill out of the proposed state.\n")

	b.WriteString("\n## What was agreed\n\n")
	writeMarkdownBullets(&b, c.Agreements)

	b.WriteString("\n## Ids touched\n\n")
	writeMarkdownBullets(&b, c.IDs)

	b.WriteString("\n## Procedure\n\n")
	steps := cleanList(c.Procedure)
	if len(steps) == 0 {
		b.WriteString("- none recorded\n")
	} else {
		for i, step := range steps {
			fmt.Fprintf(&b, "%d. %s\n", i+1, step)
		}
	}

	provenance := strings.TrimSpace(c.Key)
	if provenance == "" {
		provenance = "(unknown session)"
	}
	fmt.Fprintf(&b, "\n_Promoted from the closed session %s._\n", provenance)
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func writeMarkdownBullets(b *strings.Builder, values []string) {
	cleaned := cleanList(values)
	if len(cleaned) == 0 {
		b.WriteString("- none recorded\n")
		return
	}
	for _, value := range cleaned {
		fmt.Fprintf(b, "- %s\n", value)
	}
}
