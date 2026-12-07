// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/nicolasramos/odooclaw/cmd/odooclaw/internal"
	"github.com/nicolasramos/odooclaw/pkg/config"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// registrySource pairs a workspace with its session registry. Registries live
// inside each workspace, so listing every session means walking every
// workspace that already recorded one.
type registrySource struct {
	workspace string
	registry  *session.Registry
}

// NewSessionCommand builds the `session` command with `list` and `show`.
func NewSessionCommand() *cobra.Command {
	var (
		userFlag      string
		workspaceFlag string
	)

	cmd := &cobra.Command{
		Use:   "session",
		Short: "Inspect agent sessions (identity, continuity, closure)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	// Every user is listed by default: the sender id is whatever the channel
	// supplied, so guessing a default here hides real sessions.
	cmd.PersistentFlags().StringVar(&userFlag, "user", "",
		"only list sessions owned by this sender id (default: every user)")
	cmd.PersistentFlags().StringVar(&workspaceFlag, "workspace", "",
		"workspace to inspect (default: the default workspace and every agent workspace)")

	cmd.AddCommand(
		newListCommand(&userFlag, &workspaceFlag),
		newShowCommand(&workspaceFlag),
	)
	return cmd
}

func newListCommand(userFlag, workspaceFlag *string) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List sessions: id, workspace, subject, channel, last message",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			sources, err := openRegistries(*workspaceFlag, cfg)
			if err != nil {
				return err
			}
			defer closeRegistries(sources)

			var records []session.Record
			for _, src := range sources {
				listed, err := src.registry.ListFiltered(session.Filter{UserID: *userFlag})
				if err != nil {
					return err
				}
				records = append(records, listed...)
			}
			// Each registry sorts its own rows; the merged view keeps the
			// documented most-recently-updated-first order across workspaces.
			sort.SliceStable(records, func(i, j int) bool {
				return records[i].Updated.After(records[j].Updated)
			})

			fmt.Fprint(cmd.OutOrStdout(), renderList(records))
			return nil
		},
	}
}

func newShowCommand(workspaceFlag *string) *cobra.Command {
	return &cobra.Command{
		Use:   "show <session-id>",
		Short: "Show one session: id, identity, channel, last message, skills, changes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			sources, err := openRegistries(*workspaceFlag, cfg)
			if err != nil {
				return err
			}
			defer closeRegistries(sources)

			// The id is resolved against every workspace so `show` accepts
			// any id `list` printed, whatever workspace owns it.
			for _, src := range sources {
				rec, err := src.registry.Get(args[0])
				if err != nil {
					return err
				}
				if rec == nil {
					continue
				}
				fmt.Fprint(cmd.OutOrStdout(), renderShow(rec))
				return nil
			}
			if len(sources) == 0 {
				return fmt.Errorf("session %q not found: no workspace has recorded sessions", args[0])
			}
			return fmt.Errorf("session %q not found in %d workspace(s)", args[0], len(sources))
		},
	}
}

func loadConfig() (*config.Config, error) {
	cfg, err := internal.LoadConfig()
	if err != nil {
		return nil, fmt.Errorf("error loading config: %w", err)
	}
	return cfg, nil
}

// discoverWorkspaces returns the workspaces worth inspecting: the configured
// default workspace, the workspace declared by each configured agent, and every
// workspace-<id> directory beside the default one. The glob matters because an
// agent that is no longer in the config may still own recorded sessions.
func discoverWorkspaces(cfg *config.Config) []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		clean := filepath.Clean(expandUserPath(path))
		if seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}

	defaultWorkspace := cfg.WorkspacePath()
	add(defaultWorkspace)
	for i := range cfg.Agents.List {
		add(cfg.Agents.List[i].Workspace)
	}
	if matches, err := filepath.Glob(filepath.Join(filepath.Dir(defaultWorkspace), "workspace-*")); err == nil {
		for _, match := range matches {
			add(match)
		}
	}
	sort.Strings(out)
	return out
}

// openRegistries opens the registry of every workspace that already stored
// sessions. Workspaces without a registry file are skipped instead of created:
// inspecting sessions must not write to an install.
func openRegistries(workspaceFlag string, cfg *config.Config) ([]registrySource, error) {
	workspaces := discoverWorkspaces(cfg)
	if flag := strings.TrimSpace(workspaceFlag); flag != "" {
		workspaces = []string{filepath.Clean(expandUserPath(flag))}
	}

	var out []registrySource
	for _, workspace := range workspaces {
		path := filepath.Join(workspace, "sessions", "sessions.sqlite")
		if _, err := os.Stat(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("inspect %s: %w", path, err)
		}
		reg, err := session.OpenRegistry(path)
		if err != nil {
			return nil, fmt.Errorf("open session registry %s: %w", path, err)
		}
		out = append(out, registrySource{workspace: workspace, registry: reg})
	}
	return out, nil
}

func closeRegistries(sources []registrySource) {
	for _, src := range sources {
		_ = src.registry.Close()
	}
}

func expandUserPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	return path
}

// renderList formats the session table. Kept separate from the cobra wiring
// so the acceptance criteria (id, subject, channel, last message) are
// directly testable. The workspace column makes a multi-workspace listing
// readable and proves a session was found outside the default workspace.
func renderList(records []session.Record) string {
	if len(records) == 0 {
		return "no sessions\n"
	}
	var sb strings.Builder
	w := tabwriter.NewWriter(&sb, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tWORKSPACE\tSUBJECT\tCHANNEL\tLAST MESSAGE")
	for _, r := range records {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			r.ID, filepath.Base(r.Workspace), r.Subject, r.Channel, oneLine(r.LastMessage))
	}
	_ = w.Flush()
	return sb.String()
}

// renderShow formats a single session including its owner, proposed skills and
// applied changes (inspection criteria of NRA-6014).
func renderShow(rec *session.Record) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "id:       %s\n", rec.ID)
	fmt.Fprintf(&sb, "user:     %s\n", rec.UserID)
	fmt.Fprintf(&sb, "workspace: %s\n", rec.Workspace)
	fmt.Fprintf(&sb, "subject:  %s\n", rec.Subject)
	fmt.Fprintf(&sb, "channel:  %s\n", rec.Channel)
	fmt.Fprintf(&sb, "state:    %s\n", rec.State)
	if rec.Document != "" {
		fmt.Fprintf(&sb, "document: %s\n", rec.Document)
	}
	fmt.Fprintf(&sb, "last message: %s\n", oneLine(rec.LastMessage))
	fmt.Fprintf(&sb, "skills proposed: %s\n", joinOr(rec.SkillsProposed, "(none)"))
	fmt.Fprintf(&sb, "changes applied: %s\n", joinOr(rec.ChangesApplied, "(none)"))
	fmt.Fprintf(&sb, "created: %s\nupdated: %s\n",
		rec.Created.Format("2006-01-02 15:04:05"), rec.Updated.Format("2006-01-02 15:04:05"))
	return sb.String()
}

func oneLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	const max = 80
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

func joinOr(items []string, empty string) string {
	if len(items) == 0 {
		return empty
	}
	return strings.Join(items, ", ")
}
