// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package memory

import (
	"strings"
	"time"
)

// MaxRememberedFailures caps the failed-attempt list per session. When the
// cap is reached the oldest entry is dropped: the memory is a guard against
// hammering Odoo with the same broken module, not an archive.
const MaxRememberedFailures = 10

// AddToBatch appends a change to the session's pending batch, keeping the
// order and refusing a duplicate change id (a repeated proposal while the
// model iterates must not apply the same change twice).
func (s *SessionMemoryStore) AddToBatch(key string, change PendingChange) ([]PendingChange, error) {
	mem, err := s.Load(key)
	if err != nil {
		return nil, err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}
	for _, existing := range mem.PendingBatch {
		if existing.ChangeID == change.ChangeID {
			return mem.PendingBatch, nil
		}
	}
	if change.AddedAt.IsZero() {
		change.AddedAt = time.Now().UTC()
	}
	mem.PendingBatch = append(mem.PendingBatch, change)
	if err := s.Save(key, mem); err != nil {
		return nil, err
	}
	return mem.PendingBatch, nil
}

// ClearBatch empties the pending batch (after a successful apply).
func (s *SessionMemoryStore) ClearBatch(key string) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		return nil
	}
	mem.PendingBatch = nil
	return s.Save(key, mem)
}

// SetLastBatch records the batch the session applied (or rolled back) last.
func (s *SessionMemoryStore) SetLastBatch(key string, ref BatchRef) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}
	if ref.At.IsZero() {
		ref.At = time.Now().UTC()
	}
	mem.LastBatch = &ref
	return s.Save(key, mem)
}

// DiscardBatch gives up on the session's pending batch: the pending entries
// are emptied and the last batch pointer records the discard, so the model
// can propose again instead of being stuck on a batch the ledger refuses.
func (s *SessionMemoryStore) DiscardBatch(key string, ref BatchRef) error {
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}
	mem.PendingBatch = nil
	if ref.At.IsZero() {
		ref.At = time.Now().UTC()
	}
	mem.LastBatch = &ref
	return s.Save(key, mem)
}

// RememberFailure stores a structured registry failure, deduplicated by
// module (the newest message wins) and capped at MaxRememberedFailures.
func (s *SessionMemoryStore) RememberFailure(key string, failure FailedAttempt) error {
	failure.Module = strings.TrimSpace(failure.Module)
	if failure.Module == "" {
		return nil
	}
	mem, err := s.Load(key)
	if err != nil {
		return err
	}
	if mem == nil {
		mem = &SessionMemory{Key: key}
	}
	if failure.At.IsZero() {
		failure.At = time.Now().UTC()
	}
	replaced := false
	for i := range mem.FailedAttempts {
		if mem.FailedAttempts[i].Module == failure.Module {
			mem.FailedAttempts[i] = failure
			replaced = true
			break
		}
	}
	if !replaced {
		mem.FailedAttempts = append(mem.FailedAttempts, failure)
		if len(mem.FailedAttempts) > MaxRememberedFailures {
			mem.FailedAttempts = mem.FailedAttempts[len(mem.FailedAttempts)-MaxRememberedFailures:]
		}
	}
	return s.Save(key, mem)
}

// ForgetFailure removes one remembered failure (by module, or by
// model+dependency when no module is given) or all of them. It returns how
// many entries were removed.
func (s *SessionMemoryStore) ForgetFailure(key, module, model, dependency string, all bool) (int, error) {
	mem, err := s.Load(key)
	if err != nil {
		return 0, err
	}
	if mem == nil || len(mem.FailedAttempts) == 0 {
		return 0, nil
	}
	module = strings.TrimSpace(module)
	model = strings.TrimSpace(model)
	dependency = strings.TrimSpace(dependency)
	kept := mem.FailedAttempts[:0]
	removed := 0
	for _, attempt := range mem.FailedAttempts {
		drop := all
		if !drop && module != "" && attempt.Module == module {
			drop = true
		}
		if !drop && module == "" && model != "" && attempt.Model == model && attempt.Dependency == dependency {
			drop = true
		}
		if drop {
			removed++
			continue
		}
		kept = append(kept, attempt)
	}
	mem.FailedAttempts = kept
	if err := s.Save(key, mem); err != nil {
		return 0, err
	}
	return removed, nil
}

// RememberedFailure returns the remembered failure that blocks a new attempt
// on this module (or this model+dependency pair), or nil when nothing does.
func (s *SessionMemoryStore) RememberedFailure(key, module, model, dependency string) (*FailedAttempt, error) {
	mem, err := s.Load(key)
	if err != nil {
		return nil, err
	}
	if mem == nil {
		return nil, nil
	}
	module = strings.TrimSpace(module)
	model = strings.TrimSpace(model)
	dependency = strings.TrimSpace(dependency)
	for i := range mem.FailedAttempts {
		attempt := mem.FailedAttempts[i]
		if module != "" && attempt.Module == module {
			return &attempt, nil
		}
		if module == "" && model != "" && attempt.Model == model && attempt.Dependency == dependency {
			return &attempt, nil
		}
	}
	return nil, nil
}
