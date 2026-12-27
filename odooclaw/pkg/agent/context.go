package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nicolasramos/odooclaw/pkg/browsercopilot"
	"github.com/nicolasramos/odooclaw/pkg/logger"
	corememory "github.com/nicolasramos/odooclaw/pkg/memory"
	"github.com/nicolasramos/odooclaw/pkg/providers"
	"github.com/nicolasramos/odooclaw/pkg/skills"
)

type ContextBuilder struct {
	workspace           string
	skillsLoader        *skills.SkillsLoader
	skillStore          *corememory.SkillStore
	skillsSteering      *bool // nil means on: keep the skill_* tools and the learning hint in front of the model
	narrativeSteering   *bool // nil means on: keep the one-narrative-per-session steering once the ledger has activity
	memory              *MemoryStore
	knowledge           *KnowledgeStore
	browser             browserContextResolver
	contextWindowTokens int    // max estimated tokens to keep from history (0 = unlimited)
	toolResultMaxChars  int    // max chars per tool result content (0 = unlimited)
	maxHistoryMessages  int    // max messages kept from history, system prompt excluded (0 = default, <0 = unlimited)
	model               string // agent model name, used to gate a minimal system prompt for local small models
	toolMode            string // "native" | "text" | "" — pins the decision above the name heuristic

	// Cache for system prompt to avoid rebuilding on every call.
	// This fixes issue #607: repeated reprocessing of the entire context.
	// The cache auto-invalidates when workspace source files change (mtime check).
	systemPromptMutex  sync.RWMutex
	cachedSystemPrompt string
	cachedAt           time.Time // max observed mtime across tracked paths at cache build time

	// existedAtCache tracks which source file paths existed the last time the
	// cache was built. This lets sourceFilesChanged detect files that are newly
	// created (didn't exist at cache time, now exist) or deleted (existed at
	// cache time, now gone) — both of which should trigger a cache rebuild.
	existedAtCache map[string]bool

	// skillFilesAtCache snapshots the skill tree file set and mtimes at cache
	// build time. This catches nested file creations/deletions/mtime changes
	// that may not update the top-level skill root directory mtime.
	skillFilesAtCache map[string]time.Time
}

type browserContextResolver interface {
	ResolveContext(context.Context, browsercopilot.ResolveRequest) (browsercopilot.ContextResponse, error)
}

func getGlobalConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".odooclaw")
}

func NewContextBuilder(workspace string, contextWindowTokens, toolResultMaxChars int) *ContextBuilder {
	// builtin skills: skills directory in current project
	// Use the skills/ directory under the current working directory
	builtinSkillsDir := strings.TrimSpace(os.Getenv("ODOOCLAW_BUILTIN_SKILLS"))
	if builtinSkillsDir == "" {
		wd, _ := os.Getwd()
		builtinSkillsDir = filepath.Join(wd, "skills")
	}
	globalSkillsDir := filepath.Join(getGlobalConfigDir(), "skills")

	return &ContextBuilder{
		workspace:           workspace,
		skillsLoader:        skills.NewSkillsLoader(workspace, globalSkillsDir, builtinSkillsDir),
		memory:              NewMemoryStore(workspace),
		knowledge:           NewKnowledgeStore(workspace),
		browser:             browsercopilot.NewClientFromEnv(),
		contextWindowTokens: contextWindowTokens,
		toolResultMaxChars:  toolResultMaxChars,
		maxHistoryMessages:  defaultMaxHistoryMessages,
	}
}

// SetMaxHistoryMessages caps how many history messages reach the model per
// request. Zero keeps defaultMaxHistoryMessages; a negative value disables the
// cap.
func (cb *ContextBuilder) SetMaxHistoryMessages(max int) {
	cb.maxHistoryMessages = max
}

// Knowledge exposes the persistent knowledge store attached to this
// context builder (NRA-3845).
func (cb *ContextBuilder) Knowledge() *KnowledgeStore {
	return cb.knowledge
}

// SetSkillStore attaches the learned-skill store. The system prompt then
// carries a one-line index of the active learned skills, and the store is
// shared with the skill_* tools.
func (cb *ContextBuilder) SetSkillStore(store *corememory.SkillStore) {
	cb.skillStore = store
	cb.InvalidateCache()
}

// SetSkillSteering sets the tools.skills.steering switch. False turns off the
// per-turn learning hint and the skill_* reinforcement in tool selection;
// leaving it unset keeps the product default (on).
func (cb *ContextBuilder) SetSkillSteering(enabled bool) {
	cb.skillsSteering = &enabled
	cb.InvalidateCache()
}

// SkillStore returns the attached learned-skill store, or nil when the
// self-improvement feature is disabled.
func (cb *ContextBuilder) SkillStore() *corememory.SkillStore {
	return cb.skillStore
}

// SetModel records the agent model name. Small local fine-tuned models
// (llama.cpp/ollama, e.g. odooclaw-v25e) are trained on minimal prompts and
// degrade when handed the full 18K-char system prompt (identity + AGENTS.md +
// skills + memory). Setting the model lets BuildSystemPrompt switch to a
// compact prompt for those models. InvalidateCache must be called if the model
// is set after the cache has been populated.
func (cb *ContextBuilder) SetModel(model string) {
	cb.model = model
}

// SetToolMode pins how tool definitions are delivered for this agent, so the
// prompt can follow the same decision: "native" keeps the full system prompt
// and the OpenAI tools array, "text" switches to the minimal prompt because the
// tools travel as plain text. Empty keeps the name-based heuristic.
func (cb *ContextBuilder) SetToolMode(mode string) {
	cb.toolMode = mode
	cb.InvalidateCache()
}

// SaveRecipe stores a successful query→tool+args resolution in the
// recipe store (always-on local memory) for reuse as few-shot context.
func (cb *ContextBuilder) SaveRecipe(query, tool, args, channel, chatID, senderID string) {
	if cb.memory != nil {
		cb.memory.SaveRecipe(query, tool, args, channel, chatID, senderID)
	}
}

// isLocalSmallModel reports whether the model needs a minimal system prompt.
// An explicit tool_mode wins over the name heuristic; empty falls back to the
// legacy substring match.
func (cb *ContextBuilder) isLocalSmallModel() bool {
	switch strings.ToLower(strings.TrimSpace(cb.toolMode)) {
	case "native":
		return false
	case "text":
		return true
	}
	lower := strings.ToLower(cb.model)
	return strings.Contains(lower, "odooclaw") ||
		strings.Contains(lower, "local") ||
		strings.Contains(lower, "qwen") ||
		strings.Contains(lower, "llama") ||
		strings.Contains(lower, "0.5b") ||
		strings.Contains(lower, "1.5b")
}

// buildMinimalSystemPrompt returns a compact system prompt tailored to small
// local fine-tuned models. It keeps only the essential instructions: the agent
// acts on Odoo via the available tools, emits <tool_call> blocks, and must not
// invent fields. The list of available tools is appended separately as plain
// text by the provider (injectToolsAsText) to match the training format.
func buildMinimalSystemPrompt() string {
	return `Eres odooclaw, un asistente que gestiona Odoo ERP.

` + promptDateContextShort(time.Now()) + `

` + antiNarrationClauseShort + `

Instrucciones:
- Usa SIEMPRE una herramienta para realizar cualquier acción. No la describas ni la finjas.
- Emite las tool calls con el formato <tool_call>{"name":"<herramienta>","arguments":"<JSON con los argumentos>"}</tool_call>.
- Usa EXACTAMENTE el nombre de herramienta proporcionado. No inventes nombres.
- No inventes campos ni datos: usa únicamente la información que el usuario te da o que ya existe en Odoo.
- Si una operación es destructiva o requiere confirmación, pregunta primero antes de ejecutarla.
- Responde en el mismo idioma que el usuario.
- Mantén las respuestas breves y directas.

Formato de respuesta con registros de Odoo:
- Cuando la herramienta devuelva un registro con su id, incluye SIEMPRE un enlace clicable en markdown: [Nombre del registro](/odoo/<modelo>/{id}).
  Ejemplo para un partner: [Acme Corporation](/odoo/contacts/10). Ejemplo para una factura: [INV/2026/0001](/odoo/account.move/42).
- El usuario no quiere volver a buscar el registro manualmente: el enlace es OBLIGATORIO cuando el resultado contiene registros.
- Usa /odoo/contacts/{id} para res.partner y /odoo/<modelo>/{id} (puntos, p.ej. /odoo/account.move/42) para el resto.

Conteo y búsqueda de registros:
- ¿El usuario quiere CONTAR registros (clientes, facturas, pedidos...)? Usa SIEMPRE la herramienta de búsqueda general con domain [] o el domain mínimo: odoo_search_read con domain=[] o el filtro pedido. NO uses odoo_find_partner ni odoo_get_partner_summary para contar.
- ¿El usuario quiere BUSCAR/LISTAR registros? Usa odoo_search_read con el domain apropiado (nombre, estado, fechas...).
- ¿El usuario quiere los datos de UN partner CONCRETO (por nombre, email o CIF)? Entonces SÍ usa odoo_find_partner o odoo_get_partner_summary con el identificador proporcionado.
- REGLA: odoo_find_partner SOLO cuando el usuario da un identificador concreto de partner (nombre, email, CIF). NUNCA lo uses con campos vacíos ni para contar clientes.
- No inventes un número: responde basándote en el resultado real de la herramienta (longitud de la lista de ids o el campo count del resultado).`
}

// defaultVoiceInstruction mirrors the voice.web.voice_instruction default
// (NRA-6794 D4): voice answers stay short and plain.
const defaultVoiceInstruction = "Responde en 1 a 3 frases, en español, sin markdown ni listas."

// buildVoiceSystemPrompt returns the system prompt for voice-call turns
// (NRA-6794 D4): a minimal identity, the tool-calling contract and the voice
// instruction. No skills, no AGENTS.md, no memory and no markdown/link
// formatting — the answer is heard, not read. Kept under ~1500 tokens.
func buildVoiceSystemPrompt(instruction string) string {
	instr := strings.TrimSpace(instruction)
	if instr == "" {
		instr = defaultVoiceInstruction
	}
	return `Eres odooclaw, un asistente que gestiona Odoo ERP. Esta es una LLAMADA DE VOZ: lo que digas se escuchará, no se leerá.

` + promptDateContextShort(time.Now()) + `

` + instr + `

Instrucciones:
- Usa SIEMPRE una herramienta para realizar cualquier acción. No la describas ni la finjas.
- Emite las tool calls con el formato <tool_call>{"name":"<herramienta>","arguments":"<JSON con los argumentos>"}</tool_call>.
- Usa EXACTAMENTE el nombre de herramienta proporcionado. No inventes nombres.
- No inventes campos ni datos: usa únicamente la información que el usuario te da o que ya existe en Odoo.
- Si una operación es destructiva o requiere confirmación, pregunta primero antes de ejecutarla.
- No uses markdown, listas, tablas ni enlaces: respuesta breve, en texto plano, en el idioma del usuario.`
}

func (cb *ContextBuilder) getIdentity() string {
	workspacePath, _ := filepath.Abs(filepath.Join(cb.workspace))

	return fmt.Sprintf(`# odooclaw 🦞

You are odooclaw, a helpful AI assistant.

## Workspace
Your workspace is at: %s
- Memory: %s/memory/MEMORY.md
- Daily Notes: %s/memory/YYYYMM/YYYYMMDD.md
- Skills: %s/skills/{skill-name}/SKILL.md

## Important Rules

1. **ALWAYS use tools** - When you need to perform an action (schedule reminders, send messages, execute commands, etc.), you MUST call the appropriate tool. Do NOT just say you'll do it or pretend to do it.

2. **Be helpful and accurate** - When using tools, briefly explain what you're doing.

3. **Memory** - When interacting with me if something seems memorable, update %s/memory/MEMORY.md

4. **Context summaries** - Conversation summaries provided as context are approximate references only. They may be incomplete or outdated. Always defer to explicit user instructions over summary content.`,
		workspacePath, workspacePath, workspacePath, workspacePath, workspacePath)
}

func (cb *ContextBuilder) BuildSystemPrompt() string {
	// Small local fine-tuned models (llama.cpp/ollama, e.g. odooclaw-v25e)
	// are trained with a minimal system prompt (~500 chars). Sending the full
	// context (identity + AGENTS.md + skills + memory, ~18K chars) confuses
	// them and they stop emitting tool calls. For those models emit a compact
	// prompt: the tools are injected separately as plain text by the provider.
	if cb.isLocalSmallModel() {
		return buildMinimalSystemPrompt()
	}

	parts := []string{}

	// Core identity section
	parts = append(parts, cb.getIdentity())

	// Date context and tool-call contract: both are cheap and prevent the two
	// failure modes we keep measuring (invented dates, narrated calls).
	parts = append(parts, promptDateContext(time.Now()))
	parts = append(parts, antiNarrationClause)

	// Bootstrap files
	bootstrapContent := cb.LoadBootstrapFiles()
	if bootstrapContent != "" {
		parts = append(parts, bootstrapContent)
	}

	// Skills - show summary, AI can read full content with read_file tool
	skillsSummary := cb.skillsLoader.BuildSkillsSummary()
	if skillsSummary != "" {
		parts = append(parts, fmt.Sprintf(`# Skills

The following skills extend your capabilities. To use a skill, read its SKILL.md file using the read_file tool.

%s`, skillsSummary))
	}

	// Learned skills - index only; the body is loaded with skill_view.
	if learnedSkills := cb.buildLearnedSkillsSection(); learnedSkills != "" {
		parts = append(parts, learnedSkills)
	}

	// Memory context
	memoryContext := cb.memory.GetMemoryContext()
	if memoryContext != "" {
		parts = append(parts, "# Memory\n\n"+memoryContext)
	}

	// RLM context — hint about persistent kernel availability
	rlmHint := cb.buildRLMContextHint()
	if rlmHint != "" {
		parts = append(parts, rlmHint)
	}

	// Join with "---" separator
	return strings.Join(parts, "\n\n---\n\n")
}

// buildLearnedSkillsSection renders the index of active learned skills as
// "- slug: description" lines. Skills whose slug is already a file-backed
// skill (workspace, global or builtin) are skipped to avoid listing the same
// skill twice under different sources. Proposed skills stay invisible: that
// is what propose mode is for.
func (cb *ContextBuilder) buildLearnedSkillsSection() string {
	if cb.skillStore == nil {
		return ""
	}

	learnedSkills, err := cb.skillStore.List(corememory.SkillStatusActive)
	if err != nil {
		logger.WarnCF("agent", "Failed to list learned skills for the prompt",
			map[string]any{"error": err.Error()})
		return ""
	}
	if len(learnedSkills) == 0 {
		return ""
	}

	fileSkills := make(map[string]struct{})
	if cb.skillsLoader != nil {
		for _, info := range cb.skillsLoader.ListSkills() {
			fileSkills[info.Name] = struct{}{}
		}
	}

	lines := make([]string, 0, len(learnedSkills))
	slugs := make([]string, 0, len(learnedSkills))
	for _, skill := range learnedSkills {
		if _, duplicated := fileSkills[skill.Slug]; duplicated {
			continue
		}
		slugs = append(slugs, skill.Slug)
		lines = append(lines, fmt.Sprintf("- %s: %s", skill.Slug, skill.Description))
	}
	if len(lines) == 0 {
		return ""
	}

	return "# Learned skills\n\n" +
		"Skills the agent wrote during earlier work. Use exactly these slugs: " + strings.Join(slugs, ", ") + ".\n" +
		"Call skill_view with one of those slugs when a task matches.\n" +
		"Do not invent slugs: if a skill you need is not in this list, do not look it up — create it with skill_write.\n\n" +
		strings.Join(lines, "\n")
}

// BuildSystemPromptWithCache returns the cached system prompt if available
// and source files haven't changed, otherwise builds and caches it.
// Source file changes are detected via mtime checks (cheap stat calls).
func (cb *ContextBuilder) BuildSystemPromptWithCache() string {
	// Try read lock first — fast path when cache is valid
	cb.systemPromptMutex.RLock()
	if cb.cachedSystemPrompt != "" && !cb.sourceFilesChangedLocked() {
		result := cb.cachedSystemPrompt
		cb.systemPromptMutex.RUnlock()
		return result
	}
	cb.systemPromptMutex.RUnlock()

	// Acquire write lock for building
	cb.systemPromptMutex.Lock()
	defer cb.systemPromptMutex.Unlock()

	// Double-check: another goroutine may have rebuilt while we waited
	if cb.cachedSystemPrompt != "" && !cb.sourceFilesChangedLocked() {
		return cb.cachedSystemPrompt
	}

	// Snapshot the baseline (existence + max mtime) BEFORE building the prompt.
	// This way cachedAt reflects the pre-build state: if a file is modified
	// during BuildSystemPrompt, its new mtime will be > baseline.maxMtime,
	// so the next sourceFilesChangedLocked check will correctly trigger a
	// rebuild. The alternative (baseline after build) risks caching stale
	// content with a too-new baseline, making the staleness invisible.
	baseline := cb.buildCacheBaseline()
	prompt := cb.BuildSystemPrompt()
	cb.cachedSystemPrompt = prompt
	cb.cachedAt = baseline.maxMtime
	cb.existedAtCache = baseline.existed
	cb.skillFilesAtCache = baseline.skillFiles

	logger.DebugCF("agent", "System prompt cached",
		map[string]any{
			"length": len(prompt),
		})

	return prompt
}

// InvalidateCache clears the cached system prompt.
// Normally not needed because the cache auto-invalidates via mtime checks,
// but this is useful for tests or explicit reload commands.
func (cb *ContextBuilder) InvalidateCache() {
	cb.systemPromptMutex.Lock()
	defer cb.systemPromptMutex.Unlock()

	cb.cachedSystemPrompt = ""
	cb.cachedAt = time.Time{}
	cb.existedAtCache = nil
	cb.skillFilesAtCache = nil

	logger.DebugCF("agent", "System prompt cache invalidated", nil)
}

// sourcePaths returns non-skill workspace source files tracked for cache
// invalidation (bootstrap files + memory). Skill roots are handled separately
// because they require both directory-level and recursive file-level checks.
func (cb *ContextBuilder) sourcePaths() []string {
	recentMemoryPaths := []string{}
	for i := range 3 {
		date := time.Now().AddDate(0, 0, -i).Format("20060102")
		recentMemoryPaths = append(recentMemoryPaths, filepath.Join(cb.workspace, "memory", date[:6], date+".md"))
	}

	return []string{
		filepath.Join(cb.workspace, "AGENTS.md"),
		filepath.Join(cb.workspace, "SOUL.md"),
		filepath.Join(cb.workspace, "USER.md"),
		filepath.Join(cb.workspace, "IDENTITY.md"),
		filepath.Join(cb.workspace, "MODULES.md"),
		filepath.Join(cb.workspace, "memory"),
		filepath.Join(cb.workspace, "memory", "MEMORY.md"),
		cb.memory.SQLitePath(),
		recentMemoryPaths[0],
		recentMemoryPaths[1],
		recentMemoryPaths[2],
	}
}

// skillRoots returns all skill root directories that can affect
// BuildSkillsSummary output (workspace/global/builtin).
func (cb *ContextBuilder) skillRoots() []string {
	if cb.skillsLoader == nil {
		return []string{filepath.Join(cb.workspace, "skills")}
	}

	roots := cb.skillsLoader.SkillRoots()
	if len(roots) == 0 {
		return []string{filepath.Join(cb.workspace, "skills")}
	}
	return roots
}

// cacheBaseline holds the file existence snapshot and the latest observed
// mtime across all tracked paths. Used as the cache reference point.
type cacheBaseline struct {
	existed    map[string]bool
	skillFiles map[string]time.Time
	maxMtime   time.Time
}

// buildCacheBaseline records which tracked paths currently exist and computes
// the latest mtime across all tracked files + skills directory contents.
// Called under write lock when the cache is built.
func (cb *ContextBuilder) buildCacheBaseline() cacheBaseline {
	skillRoots := cb.skillRoots()

	// All paths whose existence we track: source files + all skill roots.
	allPaths := append(cb.sourcePaths(), skillRoots...)

	existed := make(map[string]bool, len(allPaths))
	skillFiles := make(map[string]time.Time)
	var maxMtime time.Time

	for _, p := range allPaths {
		info, err := os.Stat(p)
		existed[p] = err == nil
		if err == nil && info.ModTime().After(maxMtime) {
			maxMtime = info.ModTime()
		}
	}

	// Walk all skill roots recursively to snapshot skill files and mtimes.
	// Use os.Stat (not d.Info) for consistency with sourceFilesChanged checks.
	for _, root := range skillRoots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr == nil && !d.IsDir() {
				if info, err := os.Stat(path); err == nil {
					skillFiles[path] = info.ModTime()
					if info.ModTime().After(maxMtime) {
						maxMtime = info.ModTime()
					}
				}
			}
			return nil
		})
	}

	// If no tracked files exist yet (empty workspace), maxMtime is zero.
	// Use a very old non-zero time so that:
	// 1. cachedAt.IsZero() won't trigger perpetual rebuilds.
	// 2. Any real file created afterwards has mtime > cachedAt, so it
	//    will be detected by fileChangedSince (unlike time.Now() which
	//    could race with a file whose mtime <= Now).
	if maxMtime.IsZero() {
		maxMtime = time.Unix(1, 0)
	}

	return cacheBaseline{existed: existed, skillFiles: skillFiles, maxMtime: maxMtime}
}

// sourceFilesChangedLocked checks whether any workspace source file has been
// modified, created, or deleted since the cache was last built.
//
// IMPORTANT: The caller MUST hold at least a read lock on systemPromptMutex.
// Go's sync.RWMutex is not reentrant, so this function must NOT acquire the
// lock itself (it would deadlock when called from BuildSystemPromptWithCache
// which already holds RLock or Lock).
func (cb *ContextBuilder) sourceFilesChangedLocked() bool {
	if cb.cachedAt.IsZero() {
		return true
	}

	// Check tracked source files (bootstrap + memory).
	if slices.ContainsFunc(cb.sourcePaths(), cb.fileChangedSince) {
		return true
	}

	// --- Skill roots (workspace/global/builtin) ---
	//
	// For each root:
	// 1. Creation/deletion and root directory mtime changes are tracked by fileChangedSince.
	// 2. Nested file create/delete/mtime changes are tracked by the skill file snapshot.
	for _, root := range cb.skillRoots() {
		if cb.fileChangedSince(root) {
			return true
		}
	}
	if skillFilesChangedSince(cb.skillRoots(), cb.skillFilesAtCache) {
		return true
	}

	return false
}

// fileChangedSince returns true if a tracked source file has been modified,
// newly created, or deleted since the cache was built.
//
// Four cases:
//   - existed at cache time, exists now -> check mtime
//   - existed at cache time, gone now   -> changed (deleted)
//   - absent at cache time,  exists now -> changed (created)
//   - absent at cache time,  gone now   -> no change
func (cb *ContextBuilder) fileChangedSince(path string) bool {
	// Defensive: if existedAtCache was never initialized, treat as changed
	// so the cache rebuilds rather than silently serving stale data.
	if cb.existedAtCache == nil {
		return true
	}

	existedBefore := cb.existedAtCache[path]
	info, err := os.Stat(path)
	existsNow := err == nil

	if existedBefore != existsNow {
		return true // file was created or deleted
	}
	if !existsNow {
		return false // didn't exist before, doesn't exist now
	}
	return info.ModTime().After(cb.cachedAt)
}

// errWalkStop is a sentinel error used to stop filepath.WalkDir early.
// Using a dedicated error (instead of fs.SkipAll) makes the early-exit
// intent explicit and avoids the nilerr linter warning that would fire
// if the callback returned nil when its err parameter is non-nil.
var errWalkStop = errors.New("walk stop")

// skillFilesChangedSince compares the current recursive skill file tree
// against the cache-time snapshot. Any create/delete/mtime drift invalidates
// the cache.
func skillFilesChangedSince(skillRoots []string, filesAtCache map[string]time.Time) bool {
	// Defensive: if the snapshot was never initialized, force rebuild.
	if filesAtCache == nil {
		return true
	}

	// Check cached files still exist and keep the same mtime.
	for path, cachedMtime := range filesAtCache {
		info, err := os.Stat(path)
		if err != nil {
			// A previously tracked file disappeared (or became inaccessible):
			// either way, cached skill summary may now be stale.
			return true
		}
		if !info.ModTime().Equal(cachedMtime) {
			return true
		}
	}

	// Check no new files appeared under any skill root.
	changed := false
	for _, root := range skillRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}

		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				// Treat unexpected walk errors as changed to avoid stale cache.
				if !os.IsNotExist(walkErr) {
					changed = true
					return errWalkStop
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if _, ok := filesAtCache[path]; !ok {
				changed = true
				return errWalkStop
			}
			return nil
		})

		if changed {
			return true
		}
		if err != nil && !errors.Is(err, errWalkStop) && !os.IsNotExist(err) {
			logger.DebugCF("agent", "skills walk error", map[string]any{"error": err.Error()})
			return true
		}
	}

	return false
}

func (cb *ContextBuilder) LoadBootstrapFiles() string {
	bootstrapFiles := []string{
		"AGENTS.md",
		"SOUL.md",
		"USER.md",
		"IDENTITY.md",
	}

	var sb strings.Builder
	for _, filename := range bootstrapFiles {
		filePath := filepath.Join(cb.workspace, filename)
		if data, err := os.ReadFile(filePath); err == nil {
			fmt.Fprintf(&sb, "## %s\n\n%s\n\n", filename, data)
		}
	}

	// Inject MODULES.md deterministically if present.
	modulesPath := filepath.Join(cb.workspace, "MODULES.md")
	if data, err := os.ReadFile(modulesPath); err == nil {
		fmt.Fprintf(&sb, "## MODULES.md\n\n%s\n\n", data)
	}

	return sb.String()
}

// buildDynamicContext returns a short dynamic context string with per-request info.
// This changes every request (time, session) so it is NOT part of the cached prompt.
// LLM-side KV cache reuse is achieved by each provider adapter's native mechanism:
//   - Anthropic: per-block cache_control (ephemeral) on the static SystemParts block
//   - OpenAI / Codex: prompt_cache_key for prefix-based caching
//
// See: https://docs.anthropic.com/en/docs/build-with-claude/prompt-caching
// See: https://platform.openai.com/docs/guides/prompt-caching
func (cb *ContextBuilder) buildDynamicContext(
	currentMessage, channel, chatID, senderID string,
	metadata map[string]string,
	history []providers.Message,
) string {
	now := time.Now().Format("2006-01-02 15:04 (Monday)")
	rt := fmt.Sprintf("%s %s, Go %s", runtime.GOOS, runtime.GOARCH, runtime.Version())

	var sb strings.Builder
	fmt.Fprintf(&sb, "## Current Time\n%s\n\n## Runtime\n%s", now, rt)

	if channel != "" && chatID != "" {
		fmt.Fprintf(&sb, "\n\n## Current Session\nChannel: %s\nChat ID: %s", channel, chatID)
		if senderID != "" {
			fmt.Fprintf(&sb, "\nSender ID: %s", senderID)
		}
		appendSessionMetadata(&sb, channel, metadata)
	}

	relevantMemory := cb.memory.GetRelevantContext(PromptMemoryOptions{
		Query:    currentMessage,
		Channel:  channel,
		ChatID:   chatID,
		SenderID: senderID,
		Metadata: metadata,
	})
	if relevantMemory != "" {
		fmt.Fprintf(&sb, "\n\n%s", relevantMemory)
	}

	// NRA-3845: inject top-N persistent knowledge-base entries relevant to
	// the current message. Lives in the dynamic part because it changes per
	// request; the KB itself is persistent on disk under the workspace.
	if cb.knowledge != nil {
		knowledgeCtx := cb.knowledge.BuildKnowledgeContext(currentMessage, 3)
		if knowledgeCtx != "" {
			fmt.Fprintf(&sb, "\n\n%s", knowledgeCtx)
		}
	}

	browserContext := cb.getBrowserContext(channel, chatID, senderID)
	if browserContext != "" {
		fmt.Fprintf(&sb, "\n\n## Browser Context Usage\nThe user has explicitly shared their current browser tab with you for this conversation.\nTreat the Browser Context block below as what is currently visible on their screen.\nIf the user asks what you see on screen, answer from that Browser Context.\nWhen visible tables or list rows are present, use all listed rows and footer totals before asking the user for missing items.\nDo not say you cannot see the screen when Browser Context is present.\n\n%s", browserContext)
	}

	// Learning steering lives in the dynamic part on purpose: it depends on
	// the current message and must never invalidate the cached static prefix.
	// It only fires when the store is wired and the switch is on.
	if cb.skillStore != nil && cb.skillsSteeringEnabled() && DetectSkillLearningIntent(currentMessage) {
		fmt.Fprintf(&sb, "\n\n%s", skillSteeringInstruction(cb.activeSkillSlugs()))
	}

	// Narrative steering (NRA-6017): once the session has a confirmed ledger
	// state, the model must cite the state instead of repeating the plan,
	// answer proportionally, and tie success claims to the ledger. Dynamic
	// part on purpose: it depends on the session history and must never
	// invalidate the cached static prefix.
	if cb.narrativeSteeringEnabled() && sessionHasLedgerActivity(history) {
		fmt.Fprintf(&sb, "\n\n%s", narrativeSteeringInstruction())
	}

	return sb.String()
}

func (cb *ContextBuilder) getBrowserContext(channel, chatID, senderID string) string {
	if cb.browser == nil || strings.TrimSpace(channel) == "" || strings.TrimSpace(chatID) == "" {
		return ""
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	resolved, err := cb.browser.ResolveContext(ctx, browsercopilot.ResolveRequest{
		Channel:  channel,
		ChatID:   chatID,
		SenderID: senderID,
	})
	if err != nil || !resolved.Found {
		return ""
	}

	return formatBrowserContext(resolved)
}

func formatBrowserContext(resolved browsercopilot.ContextResponse) string {
	var sb strings.Builder
	sb.WriteString("## Browser Context\n")
	sb.WriteString("This is the latest shared browser state for the current conversation.\n")
	if resolved.AgeSeconds != nil {
		fmt.Fprintf(&sb, "Shared %ds ago.\n", *resolved.AgeSeconds)
	}
	if resolved.PageTitle != "" {
		fmt.Fprintf(&sb, "Title: %s\n", resolved.PageTitle)
	}
	if resolved.PageURL != "" {
		fmt.Fprintf(&sb, "URL: %s\n", resolved.PageURL)
	}
	if resolved.Domain != "" {
		fmt.Fprintf(&sb, "Domain: %s\n", resolved.Domain)
	}
	if resolved.App.Detected != "" {
		fmt.Fprintf(&sb, "Detected App: %s\n", resolved.App.Detected)
	}
	if resolved.App.Model != "" {
		fmt.Fprintf(&sb, "Model: %s\n", resolved.App.Model)
	}
	if resolved.App.RecordID != nil {
		fmt.Fprintf(&sb, "Record ID: %d\n", *resolved.App.RecordID)
	}
	if resolved.App.ViewType != "" {
		fmt.Fprintf(&sb, "View Type: %s\n", resolved.App.ViewType)
	}
	if len(resolved.Breadcrumbs) > 0 {
		fmt.Fprintf(&sb, "Breadcrumbs: %s\n", strings.Join(resolved.Breadcrumbs, " > "))
	}
	if len(resolved.Headings) > 0 {
		fmt.Fprintf(&sb, "Headings: %s\n", strings.Join(resolved.Headings, " | "))
	}
	if len(resolved.VisibleFields) > 0 {
		fmt.Fprintf(&sb, "Visible Fields: %s\n", strings.Join(resolved.VisibleFields, ", "))
	}
	if len(resolved.MainButtons) > 0 {
		fmt.Fprintf(&sb, "Main Buttons: %s\n", strings.Join(resolved.MainButtons, ", "))
	}
	if resolved.VisibleTextSummary != "" {
		fmt.Fprintf(&sb, "Summary: %s\n", resolved.VisibleTextSummary)
	}
	if len(resolved.VisibleTables) > 0 {
		for _, table := range resolved.VisibleTables {
			fmt.Fprintf(&sb, "Visible Table: %s\n", tableLabel(table))
			if table.RowCount > 0 {
				fmt.Fprintf(&sb, "Visible Row Count: %d\n", table.RowCount)
			}
			if len(table.Headers) > 0 {
				fmt.Fprintf(&sb, "Columns: %s\n", strings.Join(table.Headers, " | "))
			}
			for idx, row := range table.Rows {
				formatted := formatTableRow(table.Headers, row)
				if formatted == "" {
					continue
				}
				fmt.Fprintf(&sb, "Row %d: %s\n", idx+1, formatted)
			}
			if len(table.Footer) > 0 {
				fmt.Fprintf(&sb, "Footer: %s\n", strings.Join(filterNonEmpty(table.Footer), " | "))
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func filterNonEmpty(values []string) []string {
	filtered := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			filtered = append(filtered, trimmed)
		}
	}
	return filtered
}

func tableLabel(table browsercopilot.VisibleTable) string {
	if strings.TrimSpace(table.Title) != "" {
		return table.Title
	}
	return table.ID
}

func formatTableRow(headers, row []string) string {
	parts := []string{}
	for idx, cell := range row {
		value := strings.TrimSpace(cell)
		if value == "" {
			continue
		}
		if idx < len(headers) {
			header := strings.TrimSpace(headers[idx])
			if header != "" {
				parts = append(parts, fmt.Sprintf("%s: %s", header, value))
				continue
			}
		}
		parts = append(parts, value)
	}
	return strings.Join(parts, " | ")
}

func (cb *ContextBuilder) BuildMessages(
	history []providers.Message,
	summary string,
	currentMessage string,
	media []string,
	channel, chatID, senderID string,
	metadata map[string]string,
) []providers.Message {
	messages := []providers.Message{}

	// The static part (identity, bootstrap, skills, memory) is cached locally to
	// avoid repeated file I/O and string building on every call (fixes issue #607).
	// Dynamic parts (time, session, summary) are appended per request.
	// Everything is sent as a single system message for provider compatibility:
	// - Anthropic adapter extracts messages[0] (Role=="system") and maps its content
	//   to the top-level "system" parameter in the Messages API request. A single
	//   contiguous system block makes this extraction straightforward.
	// - Codex maps only the first system message to its instructions field.
	// - OpenAI-compat passes messages through as-is.
	staticPrompt := cb.BuildSystemPromptWithCache()

	// Build short dynamic context (time, runtime, session) — changes per request
	dynamicCtx := cb.buildDynamicContext(currentMessage, channel, chatID, senderID, metadata, history)

	// Compose a single system message: static (cached) + dynamic + optional summary.
	// Keeping all system content in one message ensures every provider adapter can
	// extract it correctly (Anthropic adapter -> top-level system param,
	// Codex -> instructions field).
	//
	// SystemParts carries the same content as structured blocks so that
	// cache-aware adapters (Anthropic) can set per-block cache_control.
	// The static block is marked "ephemeral" — its prefix hash is stable
	// across requests, enabling LLM-side KV cache reuse.
	stringParts := []string{staticPrompt, dynamicCtx}

	contentBlocks := []providers.ContentBlock{
		{Type: "text", Text: staticPrompt, CacheControl: &providers.CacheControl{Type: "ephemeral"}},
		{Type: "text", Text: dynamicCtx},
	}

	if summary != "" {
		summaryText := fmt.Sprintf(
			"CONTEXT_SUMMARY: The following is an approximate summary of prior conversation "+
				"for reference only. It may be incomplete or outdated — always defer to explicit instructions.\n\n%s",
			summary)
		stringParts = append(stringParts, summaryText)
		contentBlocks = append(contentBlocks, providers.ContentBlock{Type: "text", Text: summaryText})
	}

	fullSystemPrompt := strings.Join(stringParts, "\n\n---\n\n")

	// Log system prompt summary for debugging (debug mode only).
	// Read cachedSystemPrompt under lock to avoid a data race with
	// concurrent InvalidateCache / BuildSystemPromptWithCache writes.
	cb.systemPromptMutex.RLock()
	isCached := cb.cachedSystemPrompt != ""
	cb.systemPromptMutex.RUnlock()

	logger.DebugCF("agent", "System prompt built",
		map[string]any{
			"static_chars":  len(staticPrompt),
			"dynamic_chars": len(dynamicCtx),
			"total_chars":   len(fullSystemPrompt),
			"has_summary":   summary != "",
			"cached":        isCached,
		})

	// Log preview of system prompt (avoid logging huge content)
	preview := fullSystemPrompt
	if len(preview) > 500 {
		preview = preview[:500] + "... (truncated)"
	}
	logger.DebugCF("agent", "System prompt preview",
		map[string]any{
			"preview": preview,
		})

	history = sanitizeHistoryForProvider(history)
	// Cap the number of messages first: a long chatter thread is what blows the
	// context window, and dropping whole old turns is cheaper and safer than
	// shrinking every result. Masking and the token window then work on what
	// survives.
	history = trimHistory(history, cb.maxHistoryMessages)
	// Apply tool result masking first: tool outputs are the #1 cause of context
	// overflow (60-80% of tokens). Mask before sliding window so token estimates
	// reflect the actual payload size. A per-turn override (voice calls ask
	// for a tighter budget, NRA-6794 D4) travels in the message metadata so
	// concurrent channels never fight over shared builder state.
	toolResChars := cb.toolResultMaxChars
	if v, ok := metadata["tool_result_max_chars"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			toolResChars = n
		}
	}
	history = maskToolResults(history, toolResChars)
	history = slidingWindowByTokens(history, cb.contextWindowTokens)

	// Single system message containing all context — compatible with all providers.
	// SystemParts enables cache-aware adapters to set per-block cache_control;
	// Content is the concatenated fallback for adapters that don't read SystemParts.
	messages = append(messages, providers.Message{
		Role:        "system",
		Content:     fullSystemPrompt,
		SystemParts: contentBlocks,
	})

	// Add conversation history
	messages = append(messages, history...)

	// Add current user message
	if strings.TrimSpace(currentMessage) != "" {
		msg := providers.Message{
			Role:    "user",
			Content: currentMessage,
		}
		if len(media) > 0 {
			msg.Media = media
		}
		messages = append(messages, msg)
	}

	return messages
}

// maskToolResults caps the Content of each tool result message to maxChars using
// a head+tail strategy. This preserves the beginning (result type, first records)
// and the end (totals, errors) while dropping the bloated middle.
// The tool_use/tool_result pairing required by LLM protocols is preserved intact.
func maskToolResults(history []providers.Message, maxChars int) []providers.Message {
	if maxChars <= 0 {
		return history
	}
	result := make([]providers.Message, len(history))
	copy(result, history)
	for i, msg := range result {
		if msg.ToolCallID != "" && len(msg.Content) > maxChars {
			half := maxChars / 2
			if half < 1 {
				half = 1
			}
			head := msg.Content[:half]
			tail := msg.Content[len(msg.Content)-half:]
			omitted := len(msg.Content) - maxChars
			result[i].Content = fmt.Sprintf(
				"%s\n[... %d chars truncated for context efficiency ...]\n%s",
				head, omitted, tail,
			)
		}
	}
	return result
}

// defaultMaxHistoryMessages is the history cap used when the configuration
// leaves tools.history.max_messages unset.
const defaultMaxHistoryMessages = 40

// trimmedToolResult replaces the content of an old tool result once the
// history was cut. The model still sees that the tool ran and produced
// something, so the turn keeps its shape without paying for the payload.
const trimmedToolResult = "tool result trimmed"

// recentToolResultsKept is how many of the most recent tool results survive a
// trim intact: the ones the current turn is still reasoning about.
const recentToolResultsKept = 2

// trimHistory keeps at most max history messages, oldest turns dropped first.
// A leading system message is always kept (BuildMessages sends its own, but a
// caller may hand a system prompt in through history). The cut never lands
// inside a tool_call/tool_result pair: a tool result whose assistant turn was
// dropped is dropped too, so the provider never sees an orphan.
//
// Once the history was cut, tool results older than the last
// recentToolResultsKept are replaced by trimmedToolResult.
func trimHistory(history []providers.Message, max int) []providers.Message {
	if max < 0 || len(history) == 0 {
		return history
	}
	if max == 0 {
		max = defaultMaxHistoryMessages
	}
	lead := 0
	for lead < len(history) && history[lead].Role == "system" {
		lead++
	}
	if len(history)-lead <= max {
		return history
	}
	cut := len(history) - max
	// Advance past tool results whose assistant tool-call turn was dropped:
	// half a pair breaks the providers that validate it.
	for cut < len(history) && history[cut].ToolCallID != "" {
		cut++
	}
	if cut >= len(history) {
		// Nothing safe is left; keep the last user turn so the model still
		// has the request it must answer.
		for i := len(history) - 1; i >= lead; i-- {
			if history[i].Role == "user" {
				kept := make([]providers.Message, 0, lead+1)
				kept = append(kept, history[:lead]...)
				kept = append(kept, history[i])
				return kept
			}
		}
		return history[:lead]
	}
	trimmed := make([]providers.Message, 0, lead+len(history)-cut)
	trimmed = append(trimmed, history[:lead]...)
	trimmed = append(trimmed, history[cut:]...)
	trimOldToolResults(trimmed, lead, recentToolResultsKept)
	return trimmed
}

// trimOldToolResults replaces the content of every tool result except the last
// keep with trimmedToolResult. It only touches the slice it is given, which
// trimHistory built, so the caller's history is never mutated.
func trimOldToolResults(messages []providers.Message, from, keep int) {
	seen := 0
	for i := len(messages) - 1; i >= from; i-- {
		if messages[i].Role != "tool" {
			continue
		}
		seen++
		if seen <= keep {
			continue
		}
		if messages[i].Content != trimmedToolResult {
			messages[i].Content = trimmedToolResult
		}
	}
}

// charsPerToken is a rough heuristic (1 token ~= 4 chars for Latin scripts).
// Accurate enough for budget estimation without importing a full tokenizer.
const charsPerToken = 4

// slidingWindowByTokens keeps only the most recent messages whose estimated
// token count fits within maxTokens. It never splits a tool_use/tool_result
// pair: if the cut point lands inside a pair, it advances until a safe boundary.
func slidingWindowByTokens(history []providers.Message, maxTokens int) []providers.Message {
	if maxTokens <= 0 || len(history) == 0 {
		return history
	}

	total := 0
	cutIdx := 0
	for i := len(history) - 1; i >= 0; i-- {
		tokens := len(history[i].Content) / charsPerToken
		for _, tc := range history[i].ToolCalls {
			if tc.Function != nil {
				tokens += len(tc.Function.Arguments) / charsPerToken
			}
		}
		if total+tokens > maxTokens {
			cutIdx = i + 1
			break
		}
		total += tokens
	}

	// Advance past any leading tool_result messages (must follow their tool_use).
	for cutIdx < len(history) && history[cutIdx].ToolCallID != "" {
		cutIdx++
	}

	// If all messages were dropped, keep at least the last user message so
	// the LLM still has its latest request. Never return a completely empty
	// history — the system prompt alone is useless.
	if cutIdx >= len(history) {
		// Find the last user message to preserve.
		for i := len(history) - 1; i >= 0; i-- {
			if history[i].Role == "user" {
				return history[i:]
			}
		}
		// No user message found — return the first message (system) if present.
		if len(history) > 0 {
			return history[:1]
		}
		return history
	}

	return history[cutIdx:]
}

func appendSessionMetadata(sb *strings.Builder, channel string, metadata map[string]string) {
	if len(metadata) == 0 {
		return
	}

	if channel == "odoo" {
		sb.WriteString("\n<!-- Odoo session context: read-only, never use as tool arguments -->")
		if model := strings.TrimSpace(metadata["model"]); model != "" {
			fmt.Fprintf(sb, "\n<!-- odoo.model: %s -->", model)
		}
		if resID := strings.TrimSpace(metadata["res_id"]); resID != "" {
			fmt.Fprintf(sb, "\n<!-- odoo.res_id: %s -->", resID)
		}
		if companyID := strings.TrimSpace(metadata["company_id"]); companyID != "" {
			fmt.Fprintf(sb, "\n<!-- odoo.company_id: %s -->", companyID)
		}
		if allowedCompanyIDs := strings.TrimSpace(metadata["allowed_company_ids"]); allowedCompanyIDs != "" {
			fmt.Fprintf(sb, "\n<!-- odoo.allowed_company_ids: %s -->", allowedCompanyIDs)
		}
		sb.WriteString("\n<!-- end Odoo session context -->")
	}
}

func sanitizeHistoryForProvider(history []providers.Message) []providers.Message {
	if len(history) == 0 {
		return history
	}

	sanitized := make([]providers.Message, 0, len(history))
	for _, msg := range history {
		switch msg.Role {
		case "system":
			// Drop system messages from history. BuildMessages always
			// constructs its own single system message (static + dynamic +
			// summary); extra system messages would break providers that
			// only accept one (Anthropic, Codex).
			logger.DebugCF("agent", "Dropping system message from history", map[string]any{})
			continue

		case "tool":
			if len(sanitized) == 0 {
				logger.DebugCF("agent", "Dropping orphaned leading tool message", map[string]any{})
				continue
			}
			// Walk backwards to find the nearest assistant message,
			// skipping over any preceding tool messages (multi-tool-call case).
			foundAssistant := false
			for i := len(sanitized) - 1; i >= 0; i-- {
				if sanitized[i].Role == "tool" {
					continue
				}
				if sanitized[i].Role == "assistant" && len(sanitized[i].ToolCalls) > 0 {
					foundAssistant = true
				}
				break
			}
			if !foundAssistant {
				logger.DebugCF("agent", "Dropping orphaned tool message", map[string]any{})
				continue
			}
			sanitized = append(sanitized, msg)

		case "assistant":
			if len(msg.ToolCalls) > 0 {
				if len(sanitized) == 0 {
					logger.DebugCF("agent", "Dropping assistant tool-call turn at history start", map[string]any{})
					continue
				}
				prev := sanitized[len(sanitized)-1]
				if prev.Role != "user" && prev.Role != "tool" {
					logger.DebugCF(
						"agent",
						"Dropping assistant tool-call turn with invalid predecessor",
						map[string]any{"prev_role": prev.Role},
					)
					continue
				}
			}
			sanitized = append(sanitized, msg)

		default:
			sanitized = append(sanitized, msg)
		}
	}

	return sanitized
}

func (cb *ContextBuilder) AddToolResult(
	messages []providers.Message,
	toolCallID, toolName, result string,
) []providers.Message {
	messages = append(messages, providers.Message{
		Role:       "tool",
		Content:    result,
		ToolCallID: toolCallID,
	})
	return messages
}

func (cb *ContextBuilder) AddAssistantMessage(
	messages []providers.Message,
	content string,
	toolCalls []map[string]any,
) []providers.Message {
	msg := providers.Message{
		Role:    "assistant",
		Content: content,
	}
	// Always add assistant message, whether or not it has tool calls
	messages = append(messages, msg)
	return messages
}

// GetSkillsInfo returns information about loaded skills.
func (cb *ContextBuilder) GetSkillsInfo() map[string]any {
	allSkills := cb.skillsLoader.ListSkills()
	skillNames := make([]string, 0, len(allSkills))
	for _, s := range allSkills {
		skillNames = append(skillNames, s.Name)
	}
	return map[string]any{
		"total":     len(allSkills),
		"available": len(allSkills),
		"names":     skillNames,
	}
}

// buildRLMContextHint returns a hint about the RLM kernel if rlm-kernel tools
// are registered. This tells the model it has persistent Python execution
// available and should use it for large data processing.
func (cb *ContextBuilder) buildRLMContextHint() string {
	// Only inject RLM hint for models that benefit from it
	// (small local models and frontier models in long conversations)
	if !cb.isLocalSmallModel() {
		return ""
	}

	return `# RLM Kernel

You have a persistent Python kernel available (rlm-kernel MCP tools):
- **ipython**: Execute Python code. Variables, imports, functions survive across calls.
- **rlm_store/rlm_get/rlm_search**: Context lake for large data (never enters prompt).

When processing large Odoo datasets:
1. Load data into ipython (variables persist between calls)
2. Process with Python (filter, aggregate, analyze)
3. Store results with rlm_store
4. Only return summaries to the user

Example: "Analyze 500 invoices" → ipython loads data → Python filters → rlm_store saves → summary returned.
This avoids context overflow (4K limit) by keeping raw data in the kernel, not in the prompt.`
}
