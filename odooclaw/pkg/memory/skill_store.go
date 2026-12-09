package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	skillsSQLiteDBFile = "skills.sqlite"

	// SkillStatusActive marks a learned skill that is part of the prompt
	// index and can be loaded by the model.
	SkillStatusActive = "active"
	// SkillStatusProposed marks a learned skill written in propose mode. It
	// stays out of the prompt index until it is promoted (status flipped to
	// active) by an operator or a later tool.
	SkillStatusProposed = "proposed"
	// SkillStatusArchived marks a retired skill. Archiving is the only
	// retirement path and it never deletes: the row, every version and the
	// Markdown mirror stay, and the skill leaves both indexes.
	SkillStatusArchived = "archived"

	maxSkillDescriptionLength = 60
)

var (
	// skillSlugPattern is the only slug shape the store accepts:
	// 3 to 64 chars, lowercase alphanumerics and dashes, must start with an
	// alphanumeric.
	skillSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,63}$`)

	// ErrSkillNotFound is returned when a slug does not exist.
	ErrSkillNotFound = errors.New("skill not found")
	// ErrSkillExists is returned by Create for a slug already in the store.
	ErrSkillExists = errors.New("skill already exists")
	// ErrInvalidSkillSlug is returned for slugs that break skillSlugPattern.
	ErrInvalidSkillSlug = errors.New("invalid skill slug")
	// ErrSkillVersionNotFound is returned by Rollback for an unknown version.
	ErrSkillVersionNotFound = errors.New("skill version not found")
)

// Skill is one learned skill. The body is the Markdown document the model
// reads on demand; the index only carries slug and description.
type Skill struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body,omitempty"`
	Version     int    `json:"version"`
	Status      string `json:"status"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
	UsageCount  int    `json:"usage_count"`
	LastUsedAt  int64  `json:"last_used_at,omitempty"`

	// ArchiveReason and ArchivedAt document an archive decision: which skill
	// was retired and why. Archiving never deletes anything.
	ArchiveReason string `json:"archive_reason,omitempty"`
	ArchivedAt    int64  `json:"archived_at,omitempty"`
}

// SkillVersion is one historical snapshot of a skill body.
type SkillVersion struct {
	Slug        string `json:"slug"`
	Version     int    `json:"version"`
	Description string `json:"description"`
	Body        string `json:"body"`
	CreatedAt   int64  `json:"created_at"`
}

// SkillPatch carries the optional fields of an update. A nil pointer keeps
// the stored value. Status is empty to preserve the current status.
type SkillPatch struct {
	Body        *string
	Description *string
	Status      string
}

// SkillStore persists learned skills in <workspace>/memory/skills.sqlite and
// mirrors every write to <workspace>/skills/learned/<slug>/SKILL.md.
//
// The SQLite table is the source of truth: version history, status and usage
// counters live there. The Markdown mirror exists so the skill is also a
// readable file in the workspace, exactly like a hand-written skill.
type SkillStore struct {
	workspace string
	skillsDir string
	dbPath    string
	initErr   error
}

// NewSkillStore opens (or creates) the learned skills database under
// workspace/memory. The workspace is also the base for the Markdown mirror.
func NewSkillStore(workspace string) *SkillStore {
	store := &SkillStore{
		workspace: workspace,
		skillsDir: filepath.Join(workspace, "skills", "learned"),
		dbPath:    filepath.Join(workspace, "memory", skillsSQLiteDBFile),
	}
	store.initErr = store.initialize()
	return store
}

// DBPath returns the SQLite file backing the store.
func (s *SkillStore) DBPath() string {
	return s.dbPath
}

// SkillsDir returns the directory that holds the Markdown mirror.
func (s *SkillStore) SkillsDir() string {
	return s.skillsDir
}

func (s *SkillStore) initialize() error {
	if err := os.MkdirAll(filepath.Dir(s.dbPath), 0o755); err != nil {
		return fmt.Errorf("create skills memory dir: %w", err)
	}

	db, err := s.openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	return initSkillSchema(db)
}

// Create stores a new skill at version 1. The status defaults to active.
// A duplicate slug returns ErrSkillExists and never overwrites the existing
// skill: growth must go through Update, which keeps history.
func (s *SkillStore) Create(slug, name, description, body, status string) (*Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	body = strings.TrimSpace(body)
	if name == "" {
		return nil, fmt.Errorf("skill name is required")
	}
	if err := validateSkillDescription(description); err != nil {
		return nil, err
	}
	if body == "" {
		return nil, fmt.Errorf("skill body is required")
	}
	status, err = normalizeSkillStatus(status)
	if err != nil {
		return nil, err
	}

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var existing int
	err = db.QueryRow(`SELECT 1 FROM skills WHERE slug = ?`, slug).Scan(&existing)
	if err == nil {
		return nil, fmt.Errorf("%w: %q", ErrSkillExists, slug)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("check existing skill %q: %w", slug, err)
	}

	now := time.Now().Unix()
	tx, err := db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin skill create tx: %w", err)
	}

	if _, err := tx.Exec(`
		INSERT INTO skills(slug, name, description, body, version, status, created_at, updated_at, usage_count)
		VALUES(?, ?, ?, ?, 1, ?, ?, ?, 0)
	`, slug, name, description, body, status, now, now); err != nil {
		_ = tx.Rollback()
		if isUniqueConstraint(err) {
			return nil, fmt.Errorf("%w: %q", ErrSkillExists, slug)
		}
		return nil, fmt.Errorf("insert skill %q: %w", slug, err)
	}

	// The version table keeps the full history, current version included, so
	// every rollback target is addressable without a second source.
	if _, err := tx.Exec(`
		INSERT INTO skill_versions(slug, version, body, description, created_at)
		VALUES(?, 1, ?, ?, ?)
	`, slug, body, description, now); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("insert skill %q version 1: %w", slug, err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit skill create tx: %w", err)
	}

	skill := &Skill{
		Slug:        slug,
		Name:        name,
		Description: description,
		Body:        body,
		Version:     1,
		Status:      status,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.mirrorSkill(skill); err != nil {
		return skill, err
	}
	return skill, nil
}

// Update patches description and/or body, bumps the version and records the
// new snapshot in skill_versions. The previous snapshot is already there from
// the create/update that produced it.
func (s *SkillStore) Update(slug string, patch SkillPatch) (*Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}
	if patch.Body == nil && patch.Description == nil && strings.TrimSpace(patch.Status) == "" {
		return nil, fmt.Errorf("skill update requires a body, a description or a status")
	}

	current, err := s.Get(slug)
	if err != nil {
		return nil, err
	}

	body := current.Body
	if patch.Body != nil {
		body = strings.TrimSpace(*patch.Body)
		if body == "" {
			return nil, fmt.Errorf("skill body cannot be empty")
		}
	}
	description := current.Description
	if patch.Description != nil {
		description = strings.TrimSpace(*patch.Description)
		if err := validateSkillDescription(description); err != nil {
			return nil, err
		}
	}
	status := current.Status
	if strings.TrimSpace(patch.Status) != "" {
		status, err = normalizeSkillStatus(patch.Status)
		if err != nil {
			return nil, err
		}
	}

	newVersion := current.Version + 1
	now := time.Now().Unix()

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	tx, err := db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin skill update tx: %w", err)
	}

	if _, err := tx.Exec(`
		INSERT INTO skill_versions(slug, version, body, description, created_at)
		VALUES(?, ?, ?, ?, ?)
	`, slug, newVersion, body, description, now); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("insert skill %q version %d: %w", slug, newVersion, err)
	}

	if _, err := tx.Exec(`
		UPDATE skills
		SET body = ?, description = ?, version = ?, status = ?, updated_at = ?
		WHERE slug = ?
	`, body, description, newVersion, status, now, slug); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("update skill %q: %w", slug, err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit skill update tx: %w", err)
	}

	skill := &Skill{
		Slug:        slug,
		Name:        current.Name,
		Description: description,
		Body:        body,
		Version:     newVersion,
		Status:      status,
		CreatedAt:   current.CreatedAt,
		UpdatedAt:   now,
		UsageCount:  current.UsageCount,
		LastUsedAt:  current.LastUsedAt,
	}
	if err := s.mirrorSkill(skill); err != nil {
		return skill, err
	}
	return skill, nil
}

// Get returns the full skill, body included. Missing slugs return
// ErrSkillNotFound.
func (s *SkillStore) Get(slug string) (*Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	return scanSkill(db.QueryRow(`
		SELECT slug, name, description, body, version, status, created_at, updated_at, usage_count, coalesce(last_used_at, 0), coalesce(archived_at, 0), coalesce(archived_reason, '')
		FROM skills WHERE slug = ?
	`, slug))
}

// List returns skill metadata without bodies, ordered by slug so the prompt
// index is stable. An empty status lists every skill.
func (s *SkillStore) List(status string) ([]Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	query := `
		SELECT slug, name, description, version, status, created_at, updated_at, usage_count, coalesce(last_used_at, 0)
		FROM skills`
	args := []any{}
	if strings.TrimSpace(status) != "" {
		normalized, err := normalizeSkillStatus(status)
		if err != nil {
			return nil, err
		}
		query += ` WHERE status = ?`
		args = append(args, normalized)
	}
	query += ` ORDER BY slug ASC`

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("list skills: %w", err)
	}
	defer rows.Close()

	skills := []Skill{}
	for rows.Next() {
		var skill Skill
		if err := rows.Scan(
			&skill.Slug,
			&skill.Name,
			&skill.Description,
			&skill.Version,
			&skill.Status,
			&skill.CreatedAt,
			&skill.UpdatedAt,
			&skill.UsageCount,
			&skill.LastUsedAt,
		); err != nil {
			return nil, fmt.Errorf("scan skill row: %w", err)
		}
		skills = append(skills, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate skill rows: %w", err)
	}
	return skills, nil
}

// ListVersions returns the stored snapshots for a slug, oldest first.
func (s *SkillStore) ListVersions(slug string) ([]SkillVersion, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(`
		SELECT slug, version, description, body, created_at
		FROM skill_versions WHERE slug = ? ORDER BY version ASC
	`, slug)
	if err != nil {
		return nil, fmt.Errorf("list skill versions: %w", err)
	}
	defer rows.Close()

	versions := []SkillVersion{}
	for rows.Next() {
		var version SkillVersion
		if err := rows.Scan(&version.Slug, &version.Version, &version.Description, &version.Body, &version.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan skill version row: %w", err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate skill version rows: %w", err)
	}
	return versions, nil
}

// Rollback restores the body and description of an earlier version as a new
// version. History is append-only: nothing is deleted or rewritten.
func (s *SkillStore) Rollback(slug string, version int) (*Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}
	if version <= 0 {
		return nil, fmt.Errorf("version must be >= 1")
	}

	current, err := s.Get(slug)
	if err != nil {
		return nil, err
	}
	if version == current.Version {
		return nil, fmt.Errorf("skill %q is already at version %d", slug, version)
	}

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var targetBody, targetDescription string
	err = db.QueryRow(`
		SELECT body, description FROM skill_versions WHERE slug = ? AND version = ?
	`, slug, version).Scan(&targetBody, &targetDescription)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %q version %d", ErrSkillVersionNotFound, slug, version)
	}
	if err != nil {
		return nil, fmt.Errorf("read skill %q version %d: %w", slug, version, err)
	}

	newVersion := current.Version + 1
	now := time.Now().Unix()

	tx, err := db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin skill rollback tx: %w", err)
	}

	if _, err := tx.Exec(`
		INSERT INTO skill_versions(slug, version, body, description, created_at)
		VALUES(?, ?, ?, ?, ?)
	`, slug, newVersion, targetBody, targetDescription, now); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("insert rollback version %d for %q: %w", newVersion, slug, err)
	}

	if _, err := tx.Exec(`
		UPDATE skills
		SET body = ?, description = ?, version = ?, updated_at = ?
		WHERE slug = ?
	`, targetBody, targetDescription, newVersion, now, slug); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("restore skill %q: %w", slug, err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit skill rollback tx: %w", err)
	}

	skill := &Skill{
		Slug:        slug,
		Name:        current.Name,
		Description: targetDescription,
		Body:        targetBody,
		Version:     newVersion,
		Status:      current.Status,
		CreatedAt:   current.CreatedAt,
		UpdatedAt:   now,
		UsageCount:  current.UsageCount,
		LastUsedAt:  current.LastUsedAt,
	}
	if err := s.mirrorSkill(skill); err != nil {
		return skill, err
	}
	return skill, nil
}

// TouchUsage bumps the usage counters after a successful load. Unknown slugs
// keep the behaviour of Get: ErrSkillNotFound.
func (s *SkillStore) TouchUsage(slug string) error {
	if s.initErr != nil {
		return s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return err
	}

	db, err := s.openDB()
	if err != nil {
		return err
	}
	defer db.Close()

	result, err := db.Exec(`
		UPDATE skills SET usage_count = usage_count + 1, last_used_at = ? WHERE slug = ?
	`, time.Now().Unix(), slug)
	if err != nil {
		return fmt.Errorf("touch skill %q usage: %w", slug, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read skill %q usage update: %w", slug, err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: %q", ErrSkillNotFound, slug)
	}
	return nil
}

// Archive retires a skill without deleting anything. The row keeps its body and
// version, skill_versions keeps every snapshot and the Markdown mirror stays on
// disk; only the status changes, which is what takes the skill out of the active
// and proposed indexes. The reason is required and stored: an archive has to say
// which skill was retired and why, or it is indistinguishable from a mistake.
//
// Reversing an archive is an ordinary Update with status active or proposed.
func (s *SkillStore) Archive(slug, reason string) (*Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, fmt.Errorf("archiving a skill requires a reason naming the skill and why it is retired")
	}

	current, err := s.Get(slug)
	if err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	if _, err := db.Exec(`
		UPDATE skills SET status = ?, archived_at = ?, archived_reason = ?, updated_at = ? WHERE slug = ?
	`, SkillStatusArchived, now, reason, now, slug); err != nil {
		return nil, fmt.Errorf("archive skill %q: %w", slug, err)
	}

	current.Status = SkillStatusArchived
	current.ArchivedAt = now
	current.ArchiveReason = reason
	current.UpdatedAt = now
	return current, nil
}

// Restore is the way back from an archive: it flips a retired skill to the
// requested status and clears the archive stamp. It is the exact inverse of
// Archive — a status change only, with no version bump and no new snapshot,
// because the body never changed. The target status is the caller's decision
// (active publishes, proposed keeps the skill out of the prompt index); an
// empty or unknown status is rejected rather than silently defaulting to
// active, because a restore that publishes on a typo is the defect this guards
// against. Restoring a skill that is not archived is a no-op that reports its
// current status.
func (s *SkillStore) Restore(slug, targetStatus string) (*Skill, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	slug, err := ValidateSkillSlug(slug)
	if err != nil {
		return nil, err
	}
	// A restore must name its target: normalizeSkillStatus maps "" to active,
	// which would publish on a missing argument, so an empty status is rejected
	// before normalisation.
	if strings.TrimSpace(targetStatus) == "" {
		return nil, fmt.Errorf("restore requires a target status (active or proposed)")
	}
	targetStatus, err = normalizeSkillStatus(targetStatus)
	if err != nil {
		return nil, err
	}

	current, err := s.Get(slug)
	if err != nil {
		return nil, err
	}
	if current.Status != SkillStatusArchived {
		// Already live (or proposed): nothing to reverse.
		return current, nil
	}

	db, err := s.openDB()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	if _, err := db.Exec(`
		UPDATE skills SET status = ?, archived_at = NULL, archived_reason = NULL, updated_at = ? WHERE slug = ?
	`, targetStatus, time.Now().Unix(), slug); err != nil {
		return nil, fmt.Errorf("restore skill %q: %w", slug, err)
	}

	current.Status = targetStatus
	current.ArchivedAt = 0
	current.ArchiveReason = ""
	current.UpdatedAt = time.Now().Unix()
	return current, nil
}

func (s *SkillStore) openDB() (*sql.DB, error) {
	if s.initErr != nil {
		return nil, s.initErr
	}

	db, err := sql.Open(sqliteDriver, s.dbPath)
	if err != nil {
		return nil, fmt.Errorf("open skills db: %w", err)
	}

	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
	}
	for _, pragma := range pragmas {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("set skills pragma %q: %w", pragma, err)
		}
	}

	return db, nil
}

func initSkillSchema(db *sql.DB) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS skills (
			slug TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			description TEXT NOT NULL,
			body TEXT NOT NULL,
			version INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'active',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			usage_count INTEGER NOT NULL DEFAULT 0,
			last_used_at INTEGER,
			archived_at INTEGER,
			archived_reason TEXT
		)`,
		`CREATE TABLE IF NOT EXISTS skill_versions (
			slug TEXT NOT NULL,
			version INTEGER NOT NULL,
			body TEXT NOT NULL,
			description TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			PRIMARY KEY (slug, version)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_skills_status ON skills(status)`,
	}

	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("init skills schema: %w", err)
		}
	}

	// An existing skills.sqlite predates the archive columns. SQLite has no
	// IF NOT EXISTS for ADD COLUMN, so the columns are read first and added only
	// when missing; a store created before NRA-6015 keeps every row it holds.
	columns, err := skillColumns(db)
	if err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"archived_at":     "ALTER TABLE skills ADD COLUMN archived_at INTEGER",
		"archived_reason": "ALTER TABLE skills ADD COLUMN archived_reason TEXT",
	} {
		if columns[column] {
			continue
		}
		if _, err := db.Exec(definition); err != nil {
			return fmt.Errorf("add skills column %q: %w", column, err)
		}
	}

	return nil
}

// skillColumns lists the columns a skills table already has.
func skillColumns(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query(`PRAGMA table_info(skills)`)
	if err != nil {
		return nil, fmt.Errorf("read skills schema: %w", err)
	}
	defer rows.Close()

	columns := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, fmt.Errorf("scan skills schema: %w", err)
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate skills schema: %w", err)
	}
	return columns, nil
}

// ValidateSkillSlug trims the input and checks it against skillSlugPattern.
func ValidateSkillSlug(slug string) (string, error) {
	trimmed := strings.TrimSpace(slug)
	if trimmed == "" {
		return "", fmt.Errorf("%w: slug is required", ErrInvalidSkillSlug)
	}
	if !skillSlugPattern.MatchString(trimmed) {
		return "", fmt.Errorf("%w: %q must match %s", ErrInvalidSkillSlug, trimmed, skillSlugPattern.String())
	}
	return trimmed, nil
}

func validateSkillDescription(description string) error {
	if description == "" {
		return fmt.Errorf("skill description is required")
	}
	if utf8.RuneCountInString(description) > maxSkillDescriptionLength {
		return fmt.Errorf("skill description must be %d characters or fewer", maxSkillDescriptionLength)
	}
	return nil
}

func normalizeSkillStatus(status string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", SkillStatusActive:
		return SkillStatusActive, nil
	case SkillStatusProposed:
		return SkillStatusProposed, nil
	case SkillStatusArchived:
		return SkillStatusArchived, nil
	default:
		return "", fmt.Errorf("invalid skill status %q (want %q, %q or %q)", status, SkillStatusActive, SkillStatusProposed, SkillStatusArchived)
	}
}

func isUniqueConstraint(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSkill(row rowScanner) (*Skill, error) {
	var skill Skill
	err := row.Scan(
		&skill.Slug,
		&skill.Name,
		&skill.Description,
		&skill.Body,
		&skill.Version,
		&skill.Status,
		&skill.CreatedAt,
		&skill.UpdatedAt,
		&skill.UsageCount,
		&skill.LastUsedAt,
		&skill.ArchivedAt,
		&skill.ArchiveReason,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w", ErrSkillNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("scan skill: %w", err)
	}
	return &skill, nil
}

// mirrorSkill writes the human-readable copy under skills/learned. Existing
// skills elsewhere in the workspace are never touched.
func (s *SkillStore) mirrorSkill(skill *Skill) error {
	if s.skillsDir == "" || skill == nil {
		return nil
	}
	dir := filepath.Join(s.skillsDir, skill.Slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create learned skill dir %q: %w", dir, err)
	}

	content := fmt.Sprintf("---\nname: %s\ndescription: %s\nversion: %d\n---\n\n%s\n",
		yamlSingleQuote(sanitizeFrontmatterValue(skill.Name)),
		yamlSingleQuote(sanitizeFrontmatterValue(skill.Description)),
		skill.Version,
		strings.TrimSpace(skill.Body),
	)
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write learned skill mirror %q: %w", path, err)
	}
	return nil
}

// yamlSingleQuote renders a scalar as a YAML single-quoted string, which is
// always safe for descriptions that contain colons or quotes.
func yamlSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// sanitizeFrontmatterValue keeps a value on one line so a name or description
// copied from a model cannot break the YAML block.
func sanitizeFrontmatterValue(value string) string {
	return strings.Join(strings.Fields(value), " ")
}
