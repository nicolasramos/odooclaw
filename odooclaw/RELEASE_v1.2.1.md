# OdooClaw 1.2.1

Date: 2026-11-30.

## What ships

- **dev_view**: generic tool that builds an inherited view from parameters (model, type, columns, domain, order, grouping, menu). The model never writes XML. It covers list, form and kanban, creates new fields with help text and proposes the view, the action and the menu.
- **Per-turn tool selection**: the engine picks a short list (12 by default) with a fixed core and search over the message text, and keeps the full catalog reachable through find_tools. Configurable with tools.selection.mode (dynamic by default, all as the escape hatch). Per-turn savings telemetry.
- **dev_view refuses fields that do not exist**: it validates every column against the real fields of the model before proposing and returns suggestions. It never leaves a change validated with invented fields.
- **Atomic view apply**: it validates the arch against the model before creating anything, also inside x2many subviews, and deletes what was created if the apply fails. No orphan views are left behind.
- **Truthfulness guard**: if the final answer claims it created or applied something and the run contains no real apply, the engine corrects it with the reason of the last error before publishing it.
- **View walker**: the position markers of inherited archs are validated against the model of the view, not against the comodel.

## Verification

- Engine: go build, go vet and go test green (50 packages).
- Module: 22 tests, 0 failures on Odoo 18.
- Staging: live test from the chatter with LFM3 1.7B, dynamic selection 12/173 and refusal of invented columns verified in the logs.

## Notes

- The default model of the repository is still empty; staging uses LFM3-1.7B-MLX-4bit.
- The small models tested (Hammer, Phi-4-mini, Granite, Gemma 4 E4B, Qwen 3.5, LFM3 VL/Omni) do not complete the task with this prompt; the LFM3 1.7B family is the only one that gets as far as using the right tools.
