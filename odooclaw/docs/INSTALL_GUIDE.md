# OdooClaw Installation Guide (Odoo 16 / 17 / 18 / 19)

How to add OdooClaw to an Odoo you already run, or to a Doodba stack you
already maintain. Three routes, one module set.

| Route | Who it is for | Script |
|-------|---------------|--------|
| **A. Doodba (automatic)** | You run a Doodba stack (`devel.yaml` / `prod.yaml` at the project root) | [`scripts/install_doodba.sh`](../../scripts/install_doodba.sh) |
| **B. Native Odoo (automatic)** | You run Odoo natively (own `odoo.conf` + addons dir), no Doodba | [`scripts/install_native.sh`](../../scripts/install_native.sh) |
| **C. Manual** | You want to place the files yourself | none — steps below |

Both automatic installers:

- install `mail_bot_odooclaw` **and its dependency `odooclaw_mcp`** (Odoo
  refuses to install the bot without it);
- accept the same CLI contract: `--help`, `--version [ver]`,
  `--odoo-version <16.0|17.0|18.0|19.0>`, `--yes` (non-interactive),
  `--dry-run` (plan only, writes nothing);
- take secrets from the environment in `--yes` mode and fail readably
  (no prompt, no half-written config) when a secret is missing;
- back up every configuration file they patch (timestamped `.bak.<epoch>`)
  and keep its mode and owner.

## Version support (measured, not claimed)

Measured 2026-12-13 on mini-7192 (192.168.1.21) with fresh dedicated databases
(`--without-demo=all`, `ir_module_module.state='installed'`) — NRA-6291:

| Odoo | Module version installed | Route A (Doodba) | Route B (native) |
|------|--------------------------|------------------|------------------|
| 16.0 | 16.0.1.9.0 | ✅ installed | ✅ installed \* |
| 17.0 | 17.0.1.9.0 | ✅ installed | ✅ installed \* |
| 18.0 | 18.0.1.10.0 | ✅ installed | ✅ installed \*\* |
| 19.0 | **20.0.1.9.0** — what branch `19.0` hosts today | ⚠️ repurposed branch, historical measurement \*\*\* | ⚠️ same \*\*\* |

\* Route B on 16/17: the installer mechanics (module copy, `addons_path`
patch, compose/env generation) are version-agnostic and were measured
end-to-end on 18.0 (install exit 0, `--uninstall` restores the conf and
removes every generated file and copied module). Module installation on live
Odoo 16/17 databases was verified on the Nov-28 lab (containers
`oc16-pg`/`oc17-pg`, re-queried 2026-12-13: `installed` 16.0.1.9.0 /
17.0.1.9.0).

\*\*\* **Branch `19.0` repurposed** (verified live 2026-12-14): the
`odoo-addons` branch `19.0` now hosts the port to Odoo 20 —
`mail_bot_odooclaw` declares `"version": "20.0.1.9.0"` and loads the
new-format `security/ir.access.csv` (port commit `efaa730`,
2026-12-13T14:39:30Z); a separate `20.0` branch exists with the same
content. So `--odoo-version 19.0` clones the Odoo 20 port today, not a true
19.0 module set. The ✅ this row used to show is **historical**: it was
measured 2026-12-13, while the branch still hosted the real 19.0 modules
(the fresh-database install produced `19.0.1.9.0`; the Nov-28 lab container
`oc19-pg` shows the same, re-queried 2026-12-13). The installers were not
changed here — no review lens asked for logic changes: `--odoo-version 20.0`
is not yet accepted, and restoring a true `19.0` branch belongs to
odoo-addons governance.

\*\* 18.0 was blocked by an **upstream defect in `odooclaw_mcp@18.0`**, not by
the installers: its `data/odooclaw_mcp_tools.xml` referenced `sale`,
`purchase`, `account` and `product` model xmlids while the manifest declared
`depends: ['base', 'web']`, so a clean-database install failed with
`ValueError: External ID not found in the system: sale.model_sale_order`
(NRA-6302). Fixed in
[odoo-addons#101](https://github.com/nicolasramos/odoo-addons/pull/101),
merged 2026-12-13, and re-measured here the same day on a fresh dedicated
database (`nra6302_18`, `--without-demo=all`): install exit 0,
`mail_bot_odooclaw 18.0.1.10.0` and `odooclaw_mcp 18.0.1.0.0` in state
`installed`, the five catalogue tools present and active. Route B on 18.0
keeps its own measurement from 2026-12-12 (installer and `--uninstall` exit 0);
what changed is the module install, which is identical for both routes. The
defect class is now refused statically by the addons repository on 18.0, 19.0
and 20.0 (odoo-addons#102, #103, #104).

> The **Doodba template** repo ([`odooclaw-doodba`](https://github.com/nicolasramos/odooclaw-doodba))
> ships branches 16.0 / 17.0 / 18.0. The template branch for 19.0 is tracked
> as **NRA-6303**. For Odoo 19/20 see the repurposed-branch note above:
> `--odoo-version 19.0` clones the Odoo 20 port and `--odoo-version 20.0` is
> not yet accepted by the installers.

Channel-model note: Odoo 18 renamed `mail.channel` to `discuss.channel`;
each version's module handles the difference automatically.

---

## Route A — existing Doodba stack

Run from the **root of your Doodba project**:

```bash
# 1. Preview — writes nothing, prints the full plan:
bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_doodba.sh) \
  --dry-run --odoo-version 18.0

# 2. Install non-interactively (secrets from the environment):
ODOO_PASSWORD='your-odoo-admin-password' \
OPENAI_API_KEY='sk-...' \
  bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_doodba.sh) \
  --yes --odoo-version 18.0
```

Without `--yes` the script prompts interactively (DB name, admin user and
password, LLM provider/model/key, Browser Copilot yes/no).

What route A does:

1. Copies `mail_bot_odooclaw` + `odooclaw_mcp` (from `odoo-addons`, branch
   matching your Odoo version) into `odoo/custom/src/private/`.
2. Copies the gateway source into `./odooclaw/` (Docker build context).
3. Generates `odooclaw.yaml` (compose services: `odooclaw`, `redis`,
   optionally `browser-copilot`).
4. Adds `include: odooclaw.yaml` to `devel.yaml` / `prod.yaml` when present
   (backup first; idempotent — re-running never duplicates the entry).
5. Appends an `# OdooClaw Settings` block to `.docker/odoo.env` (backup
   first; the old block is replaced, never duplicated).

Then build and start:

```bash
docker compose -f prod.yaml -f odooclaw.yaml build
docker compose -f prod.yaml -f odooclaw.yaml up -d
```

### Environment variables for `--yes`

| Variable | Meaning | Default |
|----------|---------|---------|
| `ODOO_DB` | Odoo database name | `prod` |
| `ODOO_USERNAME` | Odoo admin user | `admin` |
| `ODOO_PASSWORD` | Odoo admin password | **required** |
| `ODOOCLAW_LLM_PROVIDER` | `openai`, `anthropic`, `openrouter`, `groq`, `ollama`, `gemini` | `openai` |
| `ODOOCLAW_LLM_MODEL` | Model name | provider default |
| `ODOOCLAW_LLM_API_BASE` | API base URL | provider default |
| `ODOOCLAW_LLM_API_KEY` | LLM API key (falls back to `OPENAI_API_KEY`) | **required** |
| `ODOOCLAW_BROWSER_COPILOT` | `1` to also install the Browser Copilot service | `0` |
| `ODOOCLAW_BROWSER_COPILOT_DOMAINS` | Allowed domains for the Browser Copilot | `<db>.com,localhost,127.0.0.1` |

---

## Route B — native Odoo (no Doodba)

For the case *"I already run Odoo on this machine — natively on Linux, or in
a plain container — and I want OdooClaw on top of it."*

```bash
# Preview — prints the exact addons_path change, writes nothing:
bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_native.sh) \
  --dry-run --odoo-version 18.0 --odoo-conf /etc/odoo/odoo.conf

# Install:
ODOO_PASSWORD='your-odoo-admin-password' \
OPENAI_API_KEY='sk-...' \
  bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_native.sh) \
  --yes --odoo-version 18.0 \
  --odoo-conf /etc/odoo/odoo.conf \
  --addons-dir /opt/odoo/addons
```

Options: `--odoo-conf <path>` (default `/etc/odoo/odoo.conf`),
`--addons-dir <path>` (default `./addons`), `--gateway-dir <path>` (default
`./odooclaw`), `--odoo-url <url>` (where Odoo is reachable *from* the
gateway container; default `http://host.docker.internal:8069`),
`--webhook-port <port>` (default `18790`, published on `127.0.0.1`).

What route B does:

1. Copies `mail_bot_odooclaw` + `odooclaw_mcp` (plus any further in-repo
   dependencies resolved from the manifests) into `--addons-dir`.
2. Backs up `odoo.conf` (timestamped) and adds `--addons-dir` to
   `addons_path` — idempotent: an entry already present is never duplicated.
3. Places the gateway source in `--gateway-dir` and generates
   `odooclaw-native.yaml` + `odooclaw-native.env`. **The gateway always runs
   in a container**; no binary is installed inside your Odoo.
4. Writes an install manifest (`.odooclaw-native-install`) recording every
   change it made.

What route B never does: install system packages, or restart your Odoo
service. Restarting Odoo is your decision (step 1 below).

### Reversibility (`--uninstall`)

From the directory where you ran the installer (the manifest lives in the
current directory):

```bash
bash <(curl -sL https://raw.githubusercontent.com/nicolasramos/odooclaw/main/scripts/install_native.sh) --uninstall
```

This form also works when you installed via `bash <(curl -sL ...)` — in that
case there is **no local `install_native.sh`** and the local-file form exits
127 (measured 2026-12-13: the process-substitution form exits 0 and restores
everything). If you cloned the repository instead, either form works from the
install directory.

It restores the recorded `addons_path` value (only if the file was not
modified since — otherwise it tells you the exact line to restore by hand),
removes the copied module directories, the generated compose/env files and
the manifest. The gateway source directory is left in place (it may contain
local edits) and reported.

### Finishing either route

1. **Restart Odoo** so the new `addons_path` takes effect
   (`systemctl restart odoo`, or restart your Odoo container).
2. Apps → **Update Apps List** → search `OdooClaw` → install
   **OdooClaw AI Bot**.
3. Settings → Technical → Parameters → System Parameters: create
   `odooclaw.webhook_url`:
   - Route A (gateway in the Doodba compose network):
     `http://odooclaw:18790/webhook/odoo`
   - Route B (gateway container on the Odoo host):
     `http://127.0.0.1:18790/webhook/odoo` (use the address your Odoo can
     reach the gateway on).

   The same screen needs the reply token the module's webhook controller
   checks (`X-OdooClaw-Token`). Without it, or with a value that does not
   match the gateway's, every reply is rejected with
   `401 "no security configuration"` (missing) or `401 "invalid token"`
   (mismatch):

   - Route A: `odooclaw.reply_token` = the value of the
     `ODOOCLAW_REPLY_TOKEN` line in `.docker/odoo.env` (the installer
     generated it; the file is `chmod 600`).
   - Route B: already written by the installer, nothing to do. If the
     installer warned that it could not reach Odoo, use the value of the
     `ODOOCLAW_REPLY_TOKEN` line in `odooclaw-native.env`.
   - Route C: any long random value (`openssl rand -hex 32`) here and the
     same value in the gateway's `ODOOCLAW_REPLY_TOKEN`. Putting the
     caller network in `odooclaw.allowed_ips` is an alternative to the
     token.
4. Start the gateway (route A: `docker compose -f prod.yaml -f odooclaw.yaml
   up -d`; route B: `docker compose -f odooclaw-native.yaml up -d --build`).
5. Test in Discuss: open a conversation and type `@OdooClaw hello`.

---

## Route C — manual

1. Clone `https://github.com/nicolasramos/odoo-addons.git` (branch `16.0`,
   `17.0` or `18.0`; for Odoo 20 use branch `20.0` — branch `19.0` currently
   hosts the Odoo 20 port) and add it to your addons path — or copy just
   `mail_bot_odooclaw/` and `odooclaw_mcp/` into any directory already on
   the path.
2. Enable **Developer Mode** in Odoo (Settings → Activate the developer
   mode).
3. Apps → **Update Apps List** → search `OdooClaw` → install **OdooClaw AI
   Bot**.
4. Continue at *Finishing either route* above (webhook parameter + gateway).

---

## Troubleshooting

| Symptom | Cause / fix |
|---------|-------------|
| `[FAIL] Not inside a Doodba project...` | Route A must run from the directory holding `devel.yaml` / `prod.yaml`. |
| `[FAIL] Unsupported Odoo version: X` | Supported: 16.0, 17.0, 18.0, 19.0. Pass `--odoo-version`. |
| `[FAIL] Non-interactive mode (--yes) requires these environment variables: ODOO_PASSWORD OPENAI_API_KEY ...` | `--yes` never prompts; export the listed variables. |
| `[FAIL] Could not detect the Odoo version...` (route A) | No `odoo/custom/src/<ver>` directory; pass `--odoo-version`. |
| `[FAIL] odoo.conf not found at ...` (route B) | Pass `--odoo-conf <path>` to your Odoo configuration. |
| `[FAIL] No install manifest ... found` | `--uninstall` must run from the directory where `install_native.sh` was executed. |
| Module installs but the bot never answers | Check `odooclaw.webhook_url` (step 3 above) and that the gateway container is up (`docker compose ... ps`). |
| Webhook answers `401 "no security configuration"` or `401 "invalid token"` | `odooclaw.reply_token` is missing or does not match the gateway's `ODOOCLAW_REPLY_TOKEN`. Set the same value on both sides (step 3 above). |

## Security notes

- The generated env files (`.docker/odoo.env`, `odooclaw-native.env`)
  contain secrets: they are created with owner-only permissions where
  possible and **must never be committed to git**.
- Every touched file is backed up with a timestamp before modification.
- The installers never restart services and never install system packages.

## Testing the installers

The scripts ship with a test harness (no live Odoo needed):

```bash
bash scripts/tests/test_installers.sh
```

It covers the CLI contract, `--dry-run` non-writing, idempotency of the
compose/`addons_path` patches, readable failures on negative paths, and a
mutation self-check proving the harness fails when a script is broken. CI
runs `shellcheck` + this harness on every push (`shellcheck-installers`
job).