package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/snapshot"
)

func newSnapshotCmd() *cobra.Command {
	var (
		repo, branch, author, push, placeholder string
		maxLines                                int
		emptyDirs, init, dryRun                 bool
	)
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Commit the remote state into a bare git repository (no local copy needed)",
		Long: `Commit the current remote state into a bare git repository.

Only the remote side is read: local files, the sync state and the history
of the working copy are not touched, so it can run from any working copy
(or a directory with just .sgp/). Unchanged files are recognized by their
git blob ids, which the helper computes for this; changed files stream from
the helper straight into git. A commit is only made when something changed.
Files that change while being downloaded are fetched once more after a
short delay; if they still don't match, their previous version is kept.

The defaults come from the snapshot: section of .sgp/config.yaml. Made for
cron:

  */15 * * * * sgp -C /srv/sgp/site snapshot -q`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			s.Progress = false
			s.Annotate = false
			o, err := snapshot.Defaults(s.P)
			if err != nil {
				return err
			}
			f := cmd.Flags()
			if f.Changed("git") {
				o.Repo = repo
			}
			if f.Changed("branch") {
				o.Branch = branch
			}
			if f.Changed("author") {
				o.Author = author
			}
			if f.Changed("push") {
				o.Push = push
			}
			if f.Changed("placeholder") {
				o.Placeholder = placeholder
			}
			if f.Changed("max-lines") {
				o.MaxLines = maxLines
			}
			if f.Changed("empty-dirs") {
				o.EmptyDirs = emptyDirs
			}
			o.Init, o.DryRun = init, dryRun

			res, err := snapshot.Run(cmd.Context(), s, o)
			if res != nil {
				for _, p := range res.Failed {
					fmt.Fprintf(os.Stderr, "! %s kept changing while being downloaded; its previous version is kept\n", p)
				}
			}
			if err != nil {
				return err
			}
			if g.quiet {
				return nil
			}
			if !res.Changed() {
				fmt.Println("no changes")
				return nil
			}
			fmt.Println(res.Subject)
			fmt.Println()
			for _, l := range res.Body {
				fmt.Println(l)
			}
			fmt.Println()
			if dryRun {
				fmt.Println("dry run: nothing written")
			} else {
				fmt.Printf("committed %s\n", res.Commit)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&repo, "git", "", "bare git repository (default snapshot.repo)")
	f.BoolVar(&init, "init", false, "create the repository if it doesn't exist")
	f.StringVar(&branch, "branch", "", "branch to commit to (default main)")
	f.StringVar(&author, "author", "", `author "Name <email>" (default sgp snapshot <sgp@host>)`)
	f.StringVar(&push, "push", "", "git remote to push to after a commit")
	f.BoolVar(&emptyDirs, "empty-dirs", true, "keep empty directories with a placeholder file")
	f.StringVar(&placeholder, "placeholder", "", "placeholder file name for empty directories (default .gitkeep)")
	f.IntVar(&maxLines, "max-lines", 0, "commit message body limit; larger folders are summarized (default 1000)")
	f.BoolVarP(&dryRun, "dry-run", "n", false, "show the commit that would be made, download and write nothing")
	cmd.MarkFlagDirname("git")
	return cmd
}
