# Repository Instructions

OdooClaw is a Go gateway that puts an LLM in front of Odoo. The engine lives
under `pkg/`; the binaries are under `cmd/`. Code and identifiers are English,
comments are English, commits are conventional and must not add
`Co-Authored-By` trailers.

Build and verify with the repository Makefile:

- `go build ./...` for a compile check.
- `go test ./...` for the unit suite (`make test` also runs generation).
- `make vet`, `make fmt`, `make lint` before a pull request.

## Tool selection contract

The model never receives the whole catalogue by default. `tools.selection`
drives a per-turn short list:

- `mode`: `dynamic` (default) or `all`. `all` is the escape hatch and must
  keep the pre-selection behaviour untouched.
- `max_tools`: cap on the short list, default 12. The fixed core is never
  dropped by the cap.
- `always`: tool names that must never be missing. Defaults to the basic file
  tools plus `dev_view` and `dev_get_fields`.
- `areas`: active workspace areas. Empty means no area filtering; tools with
  no recognizable area are never filtered.

Invariants:

- The full catalogue stays registered. Selection only decides what is shown.
- `find_tools` is always offered in `dynamic` mode and searches the whole
  catalogue (up to five schemas). It is not registered in `mode=all`.
- A tool outside the short list can still be called by name; an unknown tool
  name returns the closest catalogue names instead of a silent failure.
- Ranking lives in `pkg/tools/selection` and is deterministic: token overlap
  with the tool name and description, a bonus for recently used tools, then a
  stable tie-break on the name. No embeddings.
- Every turn logs `tool selection` with the mode, offered and total counts,
  the selected names and the schema characters saved.

The per-turn hook is `runLLMIteration` in `pkg/agent/loop.go`; the config
plumbing is `resolveToolSelection` and `applyToolSelection` in
`pkg/agent/tool_selection.go`.
