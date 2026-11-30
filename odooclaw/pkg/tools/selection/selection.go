// Package selection builds the short per-turn tool list that is shown to
// the model.
//
// The full catalogue stays loaded in the registry: nothing is removed or
// disabled. On every turn Select ranks the catalogue against the user
// message, keeps a fixed core, and returns at most MaxTools definitions.
// Anything left out of the short list can still be called (the registry
// executes every registered tool) or discovered through the find_tools
// meta-tool, which searches the whole catalogue.
package selection

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/nicolasramos/odooclaw/pkg/providers"
)

// DefaultMaxTools is the size of the short list when Config.MaxTools is 0.
// The core takes five slots, so fourteen leaves nine for the ranked
// candidates: enough for the four generic dev_* builders to fit beside the
// tools the message names directly.
const DefaultMaxTools = 14

// FindToolsName is the meta-tool that searches the whole catalogue. It is
// always part of the short list, regardless of configuration.
const FindToolsName = "find_tools"

// ModeAll disables selection: every registered tool is sent, as before.
const ModeAll = "all"

// ModeDynamic enables the per-turn short list.
const ModeDynamic = "dynamic"

// DefaultAlways is the fixed core used when Config.Always is empty: the
// dev_view builder, its field reader, the generic Odoo read and write tools and
// find_tools. The plain file tools are no longer pinned: a message that wants
// them ranks them in. find_tools is added on top by Select itself, so the core
// costs five slots of the short list.
var DefaultAlways = []string{
	"dev_view",
	"dev_get_fields",
	"odoo_search_read",
	"odoo_write",
}

// Tool is one catalogue entry as the selector sees it.
type Tool struct {
	Name        string
	Description string
	// Area is the functional Odoo area the tool belongs to (accounting,
	// sales, inventory...). Empty means "no area", and tools without an
	// area are never filtered out.
	Area string
	// Definition is the provider-side schema. It is what the model
	// receives when the tool is selected.
	Definition providers.ToolDefinition
}

// FromDefinitions converts provider definitions into selector tools. areaOf
// may be nil; when it is nil every tool is treated as area-less.
func FromDefinitions(defs []providers.ToolDefinition, areaOf func(name string) string) []Tool {
	out := make([]Tool, 0, len(defs))
	for _, def := range defs {
		name := def.Function.Name
		area := ""
		if areaOf != nil {
			area = areaOf(name)
		}
		out = append(out, Tool{
			Name:        name,
			Description: def.Function.Description,
			Area:        area,
			Definition:  def,
		})
	}
	return out
}

// Definitions returns the provider definitions of the given tools, preserving
// order.
func Definitions(tools []Tool) []providers.ToolDefinition {
	out := make([]providers.ToolDefinition, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Definition)
	}
	return out
}

// Config controls one selection pass.
type Config struct {
	// Mode is ModeAll or ModeDynamic. Empty is treated as ModeDynamic.
	Mode string
	// MaxTools caps the short list. Zero means DefaultMaxTools.
	MaxTools int
	// Always lists the tool names that must never be missing. Missing
	// names are ignored. find_tools is always added when present.
	Always []string
	// Recent lists tool names used in the last turns of the conversation.
	Recent []string
	// Areas lists the workspace's active functional areas. Empty means no
	// area filtering.
	Areas []string
}

// Stats describes what one selection pass did. It feeds the per-turn
// telemetry log.
type Stats struct {
	Mode       string
	Offered    int
	Total      int
	Selected   []string
	SavedChars int
}

// Select returns the tools to offer the model this turn.
//
// With ModeAll it returns the whole catalogue untouched. With ModeDynamic it
// returns the core tools (Always plus find_tools) followed by the best
// scored candidates for message until MaxTools is reached; the core itself is
// never dropped by the cap. Ranking is
// deterministic: token overlap with the tool name weighs more than overlap
// with its description, recently used tools get a bonus, and ties break on
// the tool name so the prompt is stable across identical turns.
func Select(message string, all []Tool, cfg Config) ([]Tool, Stats) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = ModeDynamic
	}
	stats := Stats{Mode: mode, Total: len(all)}
	if mode == ModeAll {
		stats.Offered = len(all)
		stats.Selected = names(all)
		return all, stats
	}

	maxTools := cfg.MaxTools
	if maxTools <= 0 {
		maxTools = DefaultMaxTools
	}

	picked := make([]Tool, 0, maxTools)
	seen := make(map[string]bool, maxTools)
	add := func(t Tool) bool {
		if len(picked) >= maxTools || seen[t.Name] {
			return false
		}
		seen[t.Name] = true
		picked = append(picked, t)
		return true
	}

	// The core is never dropped by the cap: a missing core tool is worse
	// than a list slightly over max_tools. find_tools goes first because it
	// is the escape hatch for everything the cap leaves out.
	addCore := func(t Tool) {
		if seen[t.Name] {
			return
		}
		seen[t.Name] = true
		picked = append(picked, t)
	}
	if t, ok := lookup(all, FindToolsName); ok {
		addCore(t)
	}
	always := cfg.Always
	if len(always) == 0 {
		always = DefaultAlways
	}
	for _, raw := range coreNames(always) {
		if t, ok := lookupCore(all, raw); ok {
			addCore(t)
		}
	}

	candidates := filterByArea(all, cfg.Areas)
	// Clean before scoring: the Odoo channel prepends a record header and
	// keeps mention markup in the body, and those words would otherwise
	// rank unrelated MCP tools above the dev_* builders.
	text := cleanMessage(message)
	tokens := tokenize(text)
	boosts := intentBoosts(text)
	recent := recentSet(cfg.Recent)

	if len(tokens) == 0 {
		// No usable words: keep catalogue order so the prompt stays stable
		// and cheap models get a predictable list.
		for _, t := range candidates {
			add(t)
		}
	} else {
		type scored struct {
			tool  Tool
			score int
		}
		ranked := make([]scored, 0, len(candidates))
		for _, t := range candidates {
			if seen[t.Name] {
				continue
			}
			ranked = append(ranked, scored{tool: t, score: Score(tokens, t, recent[t.Name]) + boosts[t.Name]})
		}
		sort.SliceStable(ranked, func(i, j int) bool {
			if ranked[i].score != ranked[j].score {
				return ranked[i].score > ranked[j].score
			}
			return ranked[i].tool.Name < ranked[j].tool.Name
		})
		for _, r := range ranked {
			add(r.tool)
		}
	}

	stats.Offered = len(picked)
	stats.Selected = names(picked)
	stats.SavedChars = savedChars(all, picked)
	return picked, stats
}

// Score rates one tool against already-tokenized message words. A message that
// spells the whole tool name, with or without separators, weighs more than one
// that only matches a part of it; name matches weigh three times a description
// match; a recently used tool gets a flat bonus so follow-up turns keep the
// tool they were using.
func Score(tokens []string, tool Tool, recent bool) int {
	if len(tokens) == 0 {
		return 0
	}
	// Tokenizing the name drops the same noise words as the message, so
	// "odoo_find_pending_invoices" is indexed as "find pending invoice":
	// the parts the user would actually write.
	parts := tokenize(tool.Name)
	name := " " + strings.Join(parts, " ") + " "
	compactName := collapse(strings.Join(parts, ""))
	desc := strings.Join(tokenize(tool.Description), " ")

	score := 0
	if compactName != "" && namesTool(tokens, compactName, len(parts)) {
		// Full name match: "dev_report", "dev report" and "devreport" all
		// land here, and none of them should be beaten by a tool that only
		// shares one word.
		score += 12
	}
	for _, tok := range tokens {
		switch {
		case strings.Contains(name, " "+tok+" "):
			score += 3
		case len(tok) >= 4 && strings.Contains(compactName, tok):
			score += 2
		}
		if strings.Contains(desc, tok) {
			score++
		}
	}
	if recent {
		score += 2
	}
	return score
}

// namesTool reports whether the message tokens spell compactName, either as one
// token ("devreport") or as consecutive parts ("dev report"). The message is
// tokenized by the same rules as the tool name, so both sides compare in the
// same normalized form.
func namesTool(tokens []string, compactName string, parts int) bool {
	if parts <= 0 {
		return false
	}
	for i := range tokens {
		var b strings.Builder
		for j := i; j < len(tokens) && j < i+parts; j++ {
			b.WriteString(tokens[j])
			if b.String() == compactName {
				return true
			}
		}
	}
	return false
}

// Search ranks the catalogue against a free-text query and returns up to
// limit tools. It backs the find_tools meta-tool, so it never returns the
// meta-tool itself and never filters by area: an explicit search is the
// escape hatch when the short list missed something.
func Search(query string, all []Tool, limit int) []Tool {
	if limit <= 0 {
		limit = 5
	}
	tokens := tokenize(cleanMessage(query))
	if len(tokens) == 0 {
		return nil
	}
	type scored struct {
		tool  Tool
		score int
	}
	ranked := make([]scored, 0, len(all))
	for _, t := range all {
		if t.Name == FindToolsName {
			continue
		}
		s := Score(tokens, t, false)
		if s > 0 {
			ranked = append(ranked, scored{tool: t, score: s})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].tool.Name < ranked[j].tool.Name
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]Tool, 0, len(ranked))
	for _, r := range ranked {
		out = append(out, r.tool)
	}
	return out
}

// Suggest returns the catalogue names closest to an unknown tool name, so an
// error can point the model somewhere useful instead of failing silently.
func Suggest(name string, all []Tool, limit int) []string {
	names := make([]string, 0, len(all))
	for _, t := range all {
		names = append(names, t.Name)
	}
	return SuggestFromNames(name, names, limit)
}

// SuggestFromNames is Suggest over a plain name list, for callers that only
// have names (the registry error path).
func SuggestFromNames(name string, all []string, limit int) []string {
	if limit <= 0 {
		limit = 3
	}
	target := strings.ToLower(strings.TrimSpace(name))
	if target == "" {
		return nil
	}
	type cand struct {
		name string
		dist int
	}
	cands := make([]cand, 0, len(all))
	for _, raw := range all {
		n := strings.ToLower(raw)
		d := EditDistance(target, n)
		// Also try the canonical form without separators: "odoo:search"
		// versus "odoo_search".
		if alt := EditDistance(collapse(target), collapse(n)); alt < d {
			d = alt
		}
		cands = append(cands, cand{name: raw, dist: d})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].dist != cands[j].dist {
			return cands[i].dist < cands[j].dist
		}
		return cands[i].name < cands[j].name
	})
	// Cap the distance so unrelated names are not offered as "close".
	maxDist := len(target)/2 + 2
	out := make([]string, 0, limit)
	for _, c := range cands {
		if len(out) >= limit || c.dist > maxDist {
			break
		}
		out = append(out, c.name)
	}
	return out
}

// EditDistance is the Levenshtein distance between two strings, rune-wise.
func EditDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := 0; j <= len(rb); j++ {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func min3(a, b, c int) int {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}

// SchemaChars is the JSON size of one tool definition, which is what the
// prompt pays for it.
func SchemaChars(t Tool) int {
	if b, err := json.Marshal(t.Definition); err == nil {
		return len(b)
	}
	return len(t.Name) + len(t.Description)
}

func savedChars(all, picked []Tool) int {
	pickedChars := 0
	for _, t := range picked {
		pickedChars += SchemaChars(t)
	}
	total := 0
	for _, t := range all {
		total += SchemaChars(t)
	}
	if saved := total - pickedChars; saved > 0 {
		return saved
	}
	return 0
}

func coreNames(always []string) []string {
	out := make([]string, 0, len(always))
	seen := make(map[string]bool, len(always))
	for _, raw := range always {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func filterByArea(all []Tool, areas []string) []Tool {
	active := make(map[string]bool, len(areas))
	for _, a := range areas {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			active[a] = true
		}
	}
	if len(active) == 0 {
		return all
	}
	out := make([]Tool, 0, len(all))
	for _, t := range all {
		area := strings.ToLower(strings.TrimSpace(t.Area))
		if area == "" || active[area] {
			out = append(out, t)
		}
	}
	return out
}

func lookup(all []Tool, name string) (Tool, bool) {
	for _, t := range all {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

// lookupCore resolves a core tool name against the live catalogue. MCP tools
// arrive prefixed ("mcp_odoo-mcp_odoo_search_read"), so a bare core name such as
// "odoo_search_read" has to match the registered name that ends with it,
// otherwise the core silently shrinks.
func lookupCore(all []Tool, name string) (Tool, bool) {
	if t, ok := lookup(all, name); ok {
		return t, true
	}
	suffix := "_" + name
	for _, t := range all {
		if strings.HasSuffix(strings.ToLower(t.Name), suffix) {
			return t, true
		}
	}
	return Tool{}, false
}

// Transport noise the Odoo channel adds in front of the user text and around
// mentions. None of it carries intent, and all of it matches tool
// descriptions, so it is removed before ranking.
var (
	// "[Odoo Context: sale.order ID=21]" record header.
	odooContextBlock = regexp.MustCompile(`(?i)\[odoo context:[^\]]*\]`)
	// Any HTML tag, mention anchors included: <a href="#" data-oe-model="res.partner" data-oe-id="5">.
	htmlTag = regexp.MustCompile(`<[^>]*>`)
	// Stray Odoo editor attributes when the tag itself was already stripped.
	oeAttributes = regexp.MustCompile(`(?i)data-oe-[a-z0-9_-]+="[^"]*"`)
	// HTML entities: &nbsp;, &#39;.
	htmlEntity = regexp.MustCompile(`&(?:[a-z]+|#\d+);`)
)

// cleanMessage strips the channel noise from a message before it is tokenized.
// The words the user wrote survive; the header, the markup and the attributes
// do not.
func cleanMessage(s string) string {
	if s == "" {
		return s
	}
	s = odooContextBlock.ReplaceAllString(s, " ")
	s = htmlTag.ReplaceAllString(s, " ")
	s = oeAttributes.ReplaceAllString(s, " ")
	s = htmlEntity.ReplaceAllString(s, " ")
	return s
}

// intentBoosts maps the wording of a Spanish request to the generic dev_*
// builder it asks for. A builder whose name the message never says would
// otherwise rank below every MCP tool that shares a description word with it.
// Points are added on top of Score, so an explicit tool name still wins.
func intentBoosts(text string) map[string]int {
	words := wordSet(text)
	boosts := make(map[string]int, 6)
	add := func(points int, names ...string) {
		for _, name := range names {
			if points > boosts[name] {
				boosts[name] = points
			}
		}
	}
	// "informe", "informe pdf", "listado": a printable report.
	if hasAny(words, "informe", "listado", "reporte", "pdf") {
		add(9, "dev_report")
	}
	// "permisos", "acceso", "grupo": model access rights.
	if hasAny(words, "permiso", "acceso", "grupo") {
		add(9, "dev_acl")
	}
	// "importar", "csv", "carga": a CSV data load.
	if hasAny(words, "importar", "importacion", "csv", "carga") {
		add(9, "dev_import")
	}
	// A trigger ("cuando se confirme", "avisa") is an automation even when
	// the user never says automation. A bare "cuando" is weak on its own.
	if hasAny(words, "confirme", "confirma", "confirmar", "avisa", "avisar", "aviso", "automatiza", "automatizacion", "automatico") {
		add(9, "dev_automation")
	}
	if hasAny(words, "cuando") {
		add(3, "dev_automation")
	}
	// Views: columns, filters, menus.
	if hasAny(words, "vista", "columna", "filtro", "menu") {
		add(5, "dev_view")
	}
	if hasAny(words, "campo") {
		add(5, "dev_add_field_to_view")
	}
	return boosts
}

// wordSet is the plain word set of a message, deaccented, lowercased and
// singularized, with no stopword filtering: intent detection needs words such
// as "cuando" that ranking deliberately ignores.
func wordSet(s string) map[string]bool {
	out := make(map[string]bool)
	fields := strings.FieldsFunc(deaccent(strings.ToLower(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, f := range fields {
		out[f] = true
		out[singular(f)] = true
	}
	return out
}

func hasAny(words map[string]bool, any ...string) bool {
	for _, w := range any {
		if words[w] {
			return true
		}
	}
	return false
}

func recentSet(recent []string) map[string]bool {
	out := make(map[string]bool, len(recent))
	for _, name := range recent {
		if name = strings.TrimSpace(name); name != "" {
			out[name] = true
		}
	}
	return out
}

func names(tools []Tool) []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

func collapse(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// tokenize lowercases, strips accents, splits on anything that is not a
// letter or digit and drops stopwords and one-character noise. It also adds
// the singular form and the English canonical term for known Spanish words
// ("facturas" also matches "invoice"), so a Spanish message can hit English
// tool names without embeddings. It is the only text normalization the
// selector does, which keeps ranking cheap and reproducible.
func tokenize(s string) []string {
	s = deaccent(strings.ToLower(s))
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(fields)*2)
	seen := make(map[string]bool, len(fields)*2)
	add := func(tok string) {
		if len([]rune(tok)) < 2 || stopwords[tok] || seen[tok] {
			return
		}
		seen[tok] = true
		out = append(out, tok)
	}
	addWithAliases := func(tok string) {
		add(tok)
		for _, syn := range synonyms[tok] {
			add(syn)
		}
		sing := singular(tok)
		if sing != tok {
			add(sing)
			for _, syn := range synonyms[sing] {
				add(syn)
			}
		}
	}
	for _, f := range fields {
		addWithAliases(f)
	}
	return out
}

// singular drops the plural suffix of English and Spanish words. It is a
// heuristic, not a stemmer: it only needs to make "facturas" and "invoices"
// meet "invoice".
func singular(tok string) string {
	if len(tok) > 4 && strings.HasSuffix(tok, "es") {
		// "boxes" -> "box", but "invoices" -> "invoice" (keep the e).
		switch tok[len(tok)-3] {
		case 's', 'x', 'z', 'h':
			return tok[:len(tok)-2]
		}
	}
	if len(tok) > 3 && strings.HasSuffix(tok, "s") {
		return tok[:len(tok)-1]
	}
	return tok
}

// synonyms maps common Spanish Odoo words to the English terms used in tool
// names and descriptions. Small local models translate poorly on their own,
// so the selector does it deterministically.
var synonyms = map[string][]string{
	"factura":      {"invoice"},
	"facturar":     {"invoice"},
	"venta":        {"sale"},
	"vender":       {"sale"},
	"cliente":      {"partner", "customer"},
	"contacto":     {"partner"},
	"pedido":       {"order"},
	"presupuesto":  {"quotation", "sale"},
	"tarea":        {"task"},
	"proyecto":     {"project"},
	"compra":       {"purchase"},
	"proveedor":    {"vendor", "purchase"},
	"gasto":        {"expense"},
	"impuesto":     {"tax"},
	"albaran":      {"receipt", "delivery"},
	"entrega":      {"delivery"},
	"banco":        {"bank"},
	"conciliar":    {"reconcile"},
	"conciliacion": {"reconcile"},
	"saldo":        {"balance", "aging"},
	"antiguedad":   {"aging"},
	"horas":        {"timesheet", "hours"},
	"fichar":       {"attendance", "check"},
	"asistencia":   {"attendance"},
	"oportunidad":  {"lead", "crm"},
	"nomina":       {"payslip"},
	"inventario":   {"inventory", "stock"},
	"almacen":      {"warehouse", "stock"},
	"pago":         {"payment"},
	"pendiente":    {"pending"},
	"impagada":     {"unpaid", "pending"},
	"vencida":      {"overdue"},
	"crear":        {"create"},
	"crea":         {"create"},
	"buscar":       {"search", "find"},
	"busca":        {"search", "find"},
	"listar":       {"list"},
	"actualizar":   {"update", "write"},
	"modificar":    {"update", "write"},
	"borrar":       {"delete"},
	"eliminar":     {"delete"},
	"leer":         {"read"},
	"lee":          {"read"},
	"leo":          {"read"},
	"ver":          {"view", "read"},
	// File wording: with the file tools out of the fixed core, a file task
	// has to reach them through the words the user writes.
	"archivo":    {"file"},
	"fichero":    {"file"},
	"directorio": {"dir", "directory"},
	"carpeta":    {"dir", "directory"},
	"escribe":    {"write"},
	"escribir":   {"write"},
	"guardar":    {"write", "save"},
	"cambia":     {"update", "write"},
	"cambiar":    {"update", "write"},
	"edita":      {"edit"},
	"editar":     {"edit"},
	"vista":      {"view"},
	"vistas":     {"view"},
	"campo":      {"field", "fields"},
	"campos":     {"field", "fields"},
	// The dev_* builders: a Spanish request must reach dev_report,
	// dev_automation, dev_acl and dev_import by the word the user actually
	// writes, not only by the English name of the tool.
	"informe":        {"report"},
	"informes":       {"report"},
	"automatizacion": {"automation"},
	"automatico":     {"automation"},
	"automatica":     {"automation"},
	"permiso":        {"acl", "access"},
	"permisos":       {"acl", "access"},
	"acceso":         {"acl", "access"},
	"accesos":        {"acl", "access"},
	"importar":       {"import"},
	"importa":        {"import"},
	"importacion":    {"import"},
	"importaciones":  {"import"},
	// Trigger wording ("when an order is confirmed, notify someone") is an
	// automation even when the user never says automation.
	"confirme":  {"automation", "confirm"},
	"confirma":  {"automation", "confirm"},
	"confirmar": {"automation", "confirm"},
	"avisa":     {"automation", "message"},
	"avisar":    {"automation", "message"},
	"lista":     {"list"},
	"listas":    {"list"},
	"ocultar":   {"hide"},
	"oculta":    {"hide"},
	"menu":      {"menu"},
	"agrupar":   {"group"},
	"agrupa":    {"group"},
	"filtro":    {"filter"},
	"filtrar":   {"filter"},
	"ordena":    {"order"},
	"ordenar":   {"order"},
	"modulo":    {"module"},
	"modulos":   {"module"},
}

func deaccent(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case 'á', 'à', 'ä', 'â', 'ã':
			b.WriteRune('a')
		case 'é', 'è', 'ë', 'ê':
			b.WriteRune('e')
		case 'í', 'ì', 'ï', 'î':
			b.WriteRune('i')
		case 'ó', 'ò', 'ö', 'ô', 'õ':
			b.WriteRune('o')
		case 'ú', 'ù', 'ü', 'û':
			b.WriteRune('u')
		case 'ñ':
			b.WriteRune('n')
		case 'ç':
			b.WriteRune('c')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// stopwords covers English and Spanish function words. They carry no tool
// signal and would otherwise match every description.
var stopwords = map[string]bool{
	// English
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "been": true, "but": true, "by": true, "can": true, "could": true,
	"do": true, "does": true, "for": true, "from": true, "get": true, "has": true,
	"have": true, "how": true, "i": true, "if": true, "in": true, "into": true,
	"is": true, "it": true, "its": true, "me": true, "my": true, "no": true,
	"not": true, "of": true, "on": true, "or": true, "our": true, "please": true,
	"should": true, "so": true, "that": true, "the": true, "their": true,
	"them": true, "then": true, "there": true, "these": true, "they": true,
	"this": true, "to": true, "was": true, "we": true, "were": true, "what": true,
	"when": true, "where": true, "which": true, "who": true, "will": true,
	"with": true, "would": true, "you": true, "your": true,
	// Spanish
	"al": true, "algo": true, "como": true, "con": true, "cual": true,
	"cuando": true, "de": true, "del": true, "donde": true, "el": true,
	"ella": true, "en": true, "es": true, "esa": true, "ese": true, "eso": true,
	"esta": true, "este": true, "esto": true, "ha": true, "hay": true,
	"la": true, "las": true, "le": true, "lo": true, "los": true, "mas": true,
	"mi": true, "mis": true, "mucho": true, "muy": true,
	"nos": true, "o": true, "para": true, "pero": true, "por": true, "que": true,
	"se": true, "si": true, "sin": true, "sobre": true, "su": true, "sus": true,
	"te": true, "tu": true, "tus": true, "un": true, "una": true, "uno": true,
	"y": true, "ya": true, "yo": true,
	// Transport noise: the Odoo channel header and the mention markup carry
	// these words, and every Odoo tool description carries "Odoo model", so
	// keeping them would rank tools on channel noise instead of intent.
	"odoo": true, "href": true, "data": true, "oe": true, "model": true, "id": true,
}
