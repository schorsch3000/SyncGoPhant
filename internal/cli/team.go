package cli

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/remote"
)

func newKeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "key",
		Short: "Manage helper keys (one per user)",
		Long: `Each user should have an own key: the key id is the name shown in the
server journal and on locks, and keys can be revoked individually.

Keys added here live in the helper's data dir; the key in the helper file
itself is changed with sgp helper rotate-key.`,
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "List key ids",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			k, err := s.C.Key(cmd.Context(), "list", "", "", false)
			if err != nil {
				return err
			}
			for _, id := range k.Builtin {
				fmt.Printf("%-24s helper file%s\n", id, you(id, k.User))
			}
			sort.Strings(k.Added)
			for _, id := range k.Added {
				fmt.Printf("%-24s added%s\n", id, you(id, k.User))
			}
			return nil
		},
	}
	var secretOut string
	add := &cobra.Command{
		Use:   "add <id>",
		Short: "Create a key for a user and print its secret once",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			raw := make([]byte, 32)
			rand.Read(raw)
			sec := base64.StdEncoding.EncodeToString(raw)
			if _, err := s.C.Key(cmd.Context(), "add", args[0], sec, false); err != nil {
				return err
			}
			if secretOut != "" {
				if err := os.WriteFile(secretOut, []byte(sec+"\n"), 0o600); err != nil {
					return err
				}
				fmt.Printf("key %s added; secret written to %s\n", args[0], secretOut)
			} else {
				fmt.Printf("key %s added. Secret (shown only now, pass it on securely):\n%s\n", args[0], sec)
			}
			fmt.Printf("\nThe user joins with:\n  SGP_SECRET=<secret> sgp clone %s --root %q --key-id %s <dir>\n",
				s.P.Config.Remote.URL, s.P.Config.Remote.Root, args[0])
			return nil
		},
	}
	add.Flags().StringVar(&secretOut, "secret-file", "", "write the secret to this file instead of printing it")
	remove := &cobra.Command{
		Use:   "remove <id>",
		Short: "Revoke a key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			_, err = s.C.Key(cmd.Context(), "remove", args[0], "", false)
			if err == nil {
				fmt.Printf("key %s removed\n", args[0])
			}
			return err
		},
	}
	cmd.AddCommand(list, add, remove)
	return cmd
}

func you(id, user string) string {
	if id == user {
		return "  (you)"
	}
	return ""
}

func newLogCmd() *cobra.Command {
	var since string
	var limit int
	cmd := &cobra.Command{
		Use:   "log [path]",
		Short: "Show the server journal: who changed what, when",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			rel := ""
			if len(args) == 1 {
				rels, err := relArgs(s.P, args)
				if err != nil {
					return err
				}
				rel = rels[0]
			}
			d, err := parseAgeFlag(since)
			if err != nil {
				return err
			}
			entries, err := s.C.Journal(cmd.Context(), time.Now().Add(-d).Unix(), rel, limit)
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				fmt.Println("no changes in that period")
			}
			for _, e := range entries {
				fmt.Printf("%s  %-12s %-8s %s%s\n", time.Unix(e.Time, 0).Format("2006-01-02 15:04:05"),
					e.User, e.Op, e.Path, hashInfo(e))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&since, "since", "7d", "how far back, e.g. 2h, 7d")
	cmd.Flags().IntVarP(&limit, "limit", "n", 200, "max entries")
	return cmd
}

// hashInfo shows short content hashes for file writes.
func hashInfo(e remote.JournalEntry) string {
	short := func(h string) string {
		if len(h) > 8 {
			return h[:8]
		}
		return h
	}
	if e.Op != "put" {
		return ""
	}
	return fmt.Sprintf("  %s → %s", short(e.Old), short(e.New))
}

func parseAgeFlag(v string) (time.Duration, error) {
	if strings.HasSuffix(v, "d") {
		var n int
		if _, err := fmt.Sscanf(v, "%dd", &n); err != nil {
			return 0, fmt.Errorf("invalid duration %q", v)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return time.ParseDuration(v)
}

func newLockCmd(unlock bool) *cobra.Command {
	var message string
	var force bool
	name, short := "lock", "Lock paths (advisory: others get warned and their pushes are held)"
	if unlock {
		name, short = "unlock", "Release locks"
	}
	cmd := &cobra.Command{
		Use:   name + " <paths...>",
		Short: short,
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			rels, err := relArgs(s.P, args)
			if err != nil {
				return err
			}
			res, err := s.C.SetLocks(cmd.Context(), rels, unlock, force, message)
			if err != nil {
				return err
			}
			failed := false
			for _, r := range res {
				if r.Status == "ok" {
					fmt.Printf("%sed %s\n", name, orRoot(r.Path))
				} else {
					failed = true
					fmt.Printf("%s: %s (use --force)\n", orRoot(r.Path), r.Error)
				}
			}
			if failed {
				return errSilent
			}
			return nil
		},
	}
	if !unlock {
		cmd.Flags().StringVarP(&message, "message", "m", "", "why (shown to others)")
	}
	cmd.Flags().BoolVar(&force, "force", false, "take over or release someone else's lock")
	return cmd
}

func orRoot(p string) string {
	if p == "" {
		return "(whole tree)"
	}
	return p
}

func newLocksCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "locks",
		Short: "List locks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			locks, user, err := s.C.Locks(cmd.Context())
			if err != nil {
				return err
			}
			if len(locks) == 0 {
				fmt.Println("no locks")
				return nil
			}
			paths := make([]string, 0, len(locks))
			for p := range locks {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			for _, p := range paths {
				l := locks[p]
				fmt.Printf("%-40s %-12s %s%s  %s\n", orRoot(p), l.User, time.Unix(l.Time, 0).Format("2006-01-02 15:04"), you(l.User, user), l.Message)
			}
			return nil
		},
	}
}
