package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
)

// Batch tools (NRA-6016): several proposed changes become ONE unit that is
// applied once and rolled back once, the ledger returns the proof of every
// change, and a module that broke the registry is remembered in the session
// so the same attempt is refused before it reaches Odoo again.
//
// The session keeps the pending batch (what was accumulated this chat), the
// last applied batch (the rollback pointer) and the failed attempts. The
// ledger owns the truth; the session owns the pointers.

type devBatchToolBase struct {
	client  *DevClient
	store   *corememory.SessionMemoryStore
	channel string
	chatID  string
}

func (b *devBatchToolBase) sessionKey() string {
	if b.store == nil {
		return ""
	}
	if b.chatID == "" {
		return "default"
	}
	return b.channel + ":" + b.chatID
}

func (b *devBatchToolBase) SetMessageContext(channel, chatID, senderID string, metadata map[string]string) {
	b.channel = channel
	b.chatID = chatID
}

func devBatchJSON(v any) *ToolResult {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return NewToolResult(string(data))
}

// DevBatchAddTool accumulates a proposed change into the session's batch.
type DevBatchAddTool struct{ devBatchToolBase }

func NewDevBatchAddTool(client *DevClient, store *corememory.SessionMemoryStore) *DevBatchAddTool {
	return &DevBatchAddTool{devBatchToolBase{client: client, store: store}}
}

func (t *DevBatchAddTool) Name() string { return "dev_batch_add" }

func (t *DevBatchAddTool) Description() string {
	return "Add a proposed change (change_id from dev_propose_change) to the pending batch of this session, in order and without duplicates. When the whole request is proposed, call dev_batch_apply once: the batch applies as one unit with one rollback."
}

func (t *DevBatchAddTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"change_id": map[string]any{"type": "integer", "description": "Change id returned by dev_propose_change."},
		},
		"required": []string{"change_id"},
	}
}

func (t *DevBatchAddTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	changeID := devIntArg(args, "change_id")
	if changeID <= 0 {
		return ErrorResult("change_id is required")
	}
	key := t.sessionKey()
	if key == "" {
		return ErrorResult("session memory is not available")
	}
	detail, err := t.client.Call(ctx, "/odooclaw_evolution/api/change", map[string]any{
		"action": "detail", "change_id": changeID,
	})
	if err != nil {
		return ErrorResult(err.Error())
	}
	reference, _ := detail["reference"].(string)
	kind, _ := detail["kind"].(string)
	status, _ := detail["status"].(string)
	if status == "applied" || status == "rolled_back" {
		return ErrorResult(fmt.Sprintf("change %s is %s and cannot join a batch", reference, status))
	}
	target, _ := detail["target_model"].(string)
	if kind == "module" {
		// The remembered-failure guard must answer without touching Odoo, so
		// the module name travels with the pending entry instead of being
		// read back from the ledger on every apply.
		target = devBatchModuleFromPayload(detail["payload"])
	}
	pending, err := t.store.AddToBatch(key, corememory.PendingChange{
		ChangeID: changeID, Reference: reference, Kind: kind, Target: target,
	})
	if err != nil {
		return ErrorResult(err.Error())
	}
	return devBatchJSON(map[string]any{
		"added":         changeID,
		"reference":     reference,
		"pending_count": len(pending),
		"pending":       pending,
		"next":          "dev_batch_apply",
	})
}

// DevBatchApplyTool creates (if needed) and applies the session's batch.
type DevBatchApplyTool struct{ devBatchToolBase }

func NewDevBatchApplyTool(client *DevClient, store *corememory.SessionMemoryStore) *DevBatchApplyTool {
	return &DevBatchApplyTool{devBatchToolBase{client: client, store: store}}
}

func (t *DevBatchApplyTool) Name() string { return "dev_batch_apply" }

func (t *DevBatchApplyTool) Description() string {
	return "Apply every change accumulated with dev_batch_add as ONE batch: one apply, one rollback, and the answer carries the proof of each change (field/view/action ids, module version and probed rows). A module that previously broke the registry is refused unless retry=true."
}

func (t *DevBatchApplyTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"retry": map[string]any{"type": "boolean", "description": "Force the attempt even when the session remembers this module breaking the registry."},
		},
	}
}

func (t *DevBatchApplyTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	key := t.sessionKey()
	if key == "" {
		return ErrorResult("session memory is not available")
	}
	mem, err := t.store.Load(key)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if mem == nil || len(mem.PendingBatch) == 0 {
		return ErrorResult("the pending batch is empty: call dev_batch_add for each change first")
	}
	retry, _ := args["retry"].(bool)

	// I6: a remembered registry failure blocks the attempt before Odoo. The
	// module name comes from the pending entry, so a blocked attempt sends
	// nothing to Odoo at all.
	if !retry {
		for _, item := range mem.PendingBatch {
			if item.Kind != "module" {
				continue
			}
			module := item.Target
			if remembered, _ := t.store.RememberedFailure(key, module, "", ""); remembered != nil {
				return devBatchJSON(map[string]any{
					"refused":         true,
					"reason":          "remembered_failure",
					"module":          remembered.Module,
					"model":           remembered.Model,
					"dependency":      remembered.Dependency,
					"message":         remembered.Message,
					"previous_change": remembered.Reference,
					"next":            "fix the module and call dev_batch_apply with retry=true, or dev_forget_failure",
				})
			}
		}
	}

	ids := make([]int, 0, len(mem.PendingBatch))
	for _, item := range mem.PendingBatch {
		ids = append(ids, item.ChangeID)
	}
	created, err := t.client.Call(ctx, "/odooclaw_evolution/api/batch", map[string]any{
		"action": "create", "session_key": key,
		"name": "Gateway batch", "change_ids": ids,
	})
	if err != nil {
		return ErrorResult(err.Error())
	}
	batchID := devIntArg(created, "id")
	reference, _ := created["reference"].(string)

	applied, err := t.client.Call(ctx, "/odooclaw_evolution/api/batch", map[string]any{
		"action": "apply", "batch_id": batchID,
	})
	if err != nil {
		return ErrorResult(err.Error())
	}
	status, _ := applied["status"].(string)
	if status == "applied" {
		// The module worked: forget any remembered failure of its kind so a
		// later batch of the same module is not blocked by an old ghost.
		for _, item := range mem.PendingBatch {
			if item.Kind == "module" && item.Target != "" {
				_, _ = t.store.ForgetFailure(key, item.Target, "", "", false)
			}
		}
	} else {
		// A structured registry failure is memorized for the next attempt.
		if failure, ok := applied["failure"].(map[string]any); ok {
			module, _ := failure["module"].(string)
			if module != "" {
				model, _ := failure["model"].(string)
				dependency, _ := failure["dependency"].(string)
				message, _ := failure["message"].(string)
				_ = t.store.RememberFailure(key, corememory.FailedAttempt{
					Module: module, Model: model, Dependency: dependency,
					Message: message, Reference: reference,
				})
			}
		}
	}
	_ = t.store.SetLastBatch(key, corememory.BatchRef{
		BatchID: batchID, Reference: reference, Status: status,
	})
	if status == "applied" {
		_ = t.store.ClearBatch(key)
	}
	return devBatchJSON(applied)
}

// devBatchModuleFromPayload reads the module name out of a change detail's
// payload (a JSON string), so the remembered-failure guard can match it
// without a second round trip.
func devBatchModuleFromPayload(raw any) string {
	text, _ := raw.(string)
	var parsed map[string]any
	if json.Unmarshal([]byte(text), &parsed) == nil {
		if module, ok := parsed["module"].(string); ok {
			return strings.TrimSpace(module)
		}
	}
	return ""
}

// DevBatchRollbackTool rolls back the last batch the session applied.
type DevBatchRollbackTool struct{ devBatchToolBase }

func NewDevBatchRollbackTool(client *DevClient, store *corememory.SessionMemoryStore) *DevBatchRollbackTool {
	return &DevBatchRollbackTool{devBatchToolBase{client: client, store: store}}
}

func (t *DevBatchRollbackTool) Name() string { return "dev_batch_rollback" }

func (t *DevBatchRollbackTool) Description() string {
	return "Roll back the batch this session applied last, in one call: every artifact the batch created is removed and every change is marked rolled_back. Idempotent: a second call answers rolled_back without touching anything."
}

func (t *DevBatchRollbackTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *DevBatchRollbackTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	key := t.sessionKey()
	if key == "" {
		return ErrorResult("session memory is not available")
	}
	mem, err := t.store.Load(key)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if mem == nil || mem.LastBatch == nil || mem.LastBatch.BatchID <= 0 {
		return ErrorResult("this session has no applied batch to roll back")
	}
	result, err := t.client.Call(ctx, "/odooclaw_evolution/api/batch", map[string]any{
		"action": "rollback", "batch_id": mem.LastBatch.BatchID,
	})
	if err != nil {
		return ErrorResult(err.Error())
	}
	status, _ := result["status"].(string)
	mem.LastBatch.Status = status
	_ = t.store.SetLastBatch(key, *mem.LastBatch)
	return devBatchJSON(result)
}

// DevBatchDiscardTool gives up on the session's failed batch: the ledger
// marks it discarded and releases its changes, and the session empties its
// pending batch so the model can propose again. This is the exit the failed
// batch otherwise lacks: without it the changes stay tied to a batch the
// ledger refuses to touch.
type DevBatchDiscardTool struct{ devBatchToolBase }

func NewDevBatchDiscardTool(client *DevClient, store *corememory.SessionMemoryStore) *DevBatchDiscardTool {
	return &DevBatchDiscardTool{devBatchToolBase{client: client, store: store}}
}

func (t *DevBatchDiscardTool) Name() string { return "dev_batch_discard" }

func (t *DevBatchDiscardTool) Description() string {
	return "Give up on the batch this session last tried to apply: the ledger marks it discarded and releases its changes, and the session empties its pending batch so you can propose again. Only for batches that did not apply; an applied batch is rolled back, not discarded."
}

func (t *DevBatchDiscardTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *DevBatchDiscardTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	key := t.sessionKey()
	if key == "" {
		return ErrorResult("session memory is not available")
	}
	mem, err := t.store.Load(key)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if mem == nil || mem.LastBatch == nil || mem.LastBatch.BatchID <= 0 {
		return ErrorResult("this session has no batch to discard")
	}
	// An applied batch is not discarded: rolling it back is the real exit,
	// and discarding would leave its artifacts in place.
	if mem.LastBatch.Status == "applied" || mem.LastBatch.Status == "rolled_back" {
		return ErrorResult(fmt.Sprintf(
			"the last batch is %s: use dev_batch_rollback to revert it, not discard",
			mem.LastBatch.Status,
		))
	}
	result, err := t.client.Call(ctx, "/odooclaw_evolution/api/batch", map[string]any{
		"action": "discard", "batch_id": mem.LastBatch.BatchID,
	})
	if err != nil {
		return ErrorResult(err.Error())
	}
	status, _ := result["status"].(string)
	_ = t.store.DiscardBatch(key, corememory.BatchRef{
		BatchID: mem.LastBatch.BatchID, Reference: mem.LastBatch.Reference,
		Status: status,
	})
	return devBatchJSON(result)
}

// DevForgetFailureTool clears a remembered registry failure so the module can
// be tried again (the other way besides retry=true).
type DevForgetFailureTool struct{ devBatchToolBase }

func NewDevForgetFailureTool(client *DevClient, store *corememory.SessionMemoryStore) *DevForgetFailureTool {
	return &DevForgetFailureTool{devBatchToolBase{client: client, store: store}}
}

func (t *DevForgetFailureTool) Name() string { return "dev_forget_failure" }

func (t *DevForgetFailureTool) Description() string {
	return "Forget a remembered registry failure (by module, or by model+dependency, or all) so the next dev_batch_apply of that module reaches Odoo again."
}

func (t *DevForgetFailureTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"module":     map[string]any{"type": "string", "description": "Module whose failure to forget."},
			"model":      map[string]any{"type": "string", "description": "Model of the failure to forget (with dependency)."},
			"dependency": map[string]any{"type": "string", "description": "Dependency/xmlid of the failure to forget (with model)."},
			"all":        map[string]any{"type": "boolean", "description": "Forget every remembered failure of this session."},
		},
	}
}

func (t *DevForgetFailureTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	key := t.sessionKey()
	if key == "" {
		return ErrorResult("session memory is not available")
	}
	all, _ := args["all"].(bool)
	module := devStringArg(args, "module")
	model := devStringArg(args, "model")
	dependency := devStringArg(args, "dependency")
	if !all && module == "" && model == "" {
		return ErrorResult("pass module, model+dependency, or all=true")
	}
	removed, err := t.store.ForgetFailure(key, module, model, dependency, all)
	if err != nil {
		return ErrorResult(err.Error())
	}
	return devBatchJSON(map[string]any{"forgotten": removed})
}
