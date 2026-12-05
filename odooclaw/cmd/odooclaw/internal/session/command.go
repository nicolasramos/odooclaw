// OdooClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 OdooClaw contributors

package session

import (
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/nicolasramos/odooclaw/cmd/odooclaw/internal"
	"github.com/nicolasramos/odooclaw/pkg/session"
)

// registryFn abstracts opening the session registry so tests can inject a
// temporary database.
type registryFn func() (*session.Registry, error)

// NewSessionCommand builds the `session` command with `list` and `show`.
func NewSessionCommand() *cobra.Command {
	var userFlag string

	openRegistry := func() (*session.Registry, error) {
		cfg, err := internal.LoadConfig()
		if err != nil {
			return nil, fmt.Errorf("error loading config: %w", err)
		}
		path := filepath.Join(cfg.WorkspacePath(), "sessions", "sessions.sqlite")
		return session.OpenRegistry(path)
	}

	cmd := &cobra.Command{
		Use:   "session",
		Short: "Inspect agent sessions (identity, continuity, closure)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.PersistentFlags().StringVar(&userFlag, "user", "default",
		"user whose sessions are listed (sessions never cross users)")

	cmd.AddCommand(
		newListCommand(openRegistry, &userFlag),
		newShowCommand(openRegistry),
	)
	return cmd
}

func newListCommand(open registryFn, userFlag *string) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List sessions: id, subject, channel, last message",
		RunE: func(cmd *cobra.Command, _ []string) error {
			reg, err := open()
			if err != nil {
				return err
			}
			defer reg.Close()

			records, err := reg.List(*userFlag, workspaceFromConfig())
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), renderList(records))
			return nil
		},
	}
}

func newShowCommand(open registryFn) *cobra.Command {
	return &cobra.Command{
		Use:   "show <session-id>",
		Short: "Show one session: id, subject, channel, last message, skills, changes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := open()
			if err != nil {
				return err
			}
			defer reg.Close()

			rec, err := reg.Get(args[0])
			if err != nil {
				return err
			}
			if rec == nil {
				return fmt.Errorf("session %q not found", args[0])
			}
			fmt.Fprint(cmd.OutOrStdout(), renderShow(rec))
			return nil
		},
	}
}

func workspaceFromConfig() string {
	cfg, err := internal.LoadConfig()
	if err != nil {
		return ""
	}
	return cfg.WorkspacePath()
}

// renderList formats the session table. Kept separate from the cobra wiring
// so the acceptance criteria (id, subject, channel, last message) are
// directly testable.
func renderList(records []session.Record) string {
	if len(records) == 0 {
		return "no sessions\n"
	}
	var sb strings.Builder
	w := tabwriter.NewWriter(&sb, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSUBJECT\tCHANNEL\tLAST MESSAGE")
	for _, r := range records {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ID, r.Subject, r.Channel, oneLine(r.LastMessage))
	}
	_ = w.Flush()
	return sb.String()
}

// renderShow formats a single session including proposed skills and applied
// changes (inspection criteria of NRA-6014).
func renderShow(rec *session.Record) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "id:       %s\n", rec.ID)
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
