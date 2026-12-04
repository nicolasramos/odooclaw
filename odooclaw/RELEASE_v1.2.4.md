# OdooClaw 1.2.4

## Fixed

- Skills steering: the model now uses the real slugs and calls the right tool.
  - `skill_list` is offered every turn; `skill_view` is added when there are active skills.
  - A learning request in the message (Spanish or English) pins `skill_write` and injects an instruction with the slug rules.
  - The `Learned skills` section lists the exact slugs and forbids inventing new ones.
  - `skill_view` on an unknown slug returns the available slugs instead of a bare error; `skill_list` has a stable header even when empty.
  - `tools.skills.steering` (default true) turns the reinforcement off when needed.

## Verified on staging

- `tools_count=44`, image `odooclaw-live:skills2` (`sha256:f6dba9cb6999a47e4a60baff6ab656fa8f92f51a5bfe11c3a2cc112178fad6cc`).
- Real chatter cycle: `skill_write` with `review-sale-order-pending`, `skill_patch` to version 2, `skill_rollback` to version 1 as version 3.
- New turn with no tool calls: the model quoted the exact slug from the prompt index.
- SQLite rows and `skills/learned/<slug>/SKILL.md` checked; the test skill was removed afterwards.
- `go build`, `go vet` and `go test ./...` green (50 packages).

## Modules

`odooclaw_evolution` unchanged at 16.0.1.2.1, 17.0.1.2.1, 18.0.1.2.1 and 19.0.1.2.1. The attached zips are the same artifacts published with 1.2.3.
