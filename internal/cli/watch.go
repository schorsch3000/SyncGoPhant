package cli

import (
	"github.com/spf13/cobra"
)

func newWatchCmd() *cobra.Command {
	var (
		poll, debounce, autoMerge string
		noPull, noNotify, yes     bool
	)
	cmd := &cobra.Command{
		Use:   "watch [paths...]",
		Short: "Upload local changes as they happen and pull remote changes periodically",
		Long: `Watch the working copy and sync continuously.

Local saves are uploaded after a short debounce. If the remote file changed
too, the change is merged automatically when the merge is clean and the PHP
syntax check passes; otherwise nothing is uploaded and you get a warning
(and a desktop notification). The remote side is polled for changes.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, scope, err := prepare(args)
			if err != nil {
				return err
			}
			o := s.WatchDefaults()
			o.Scope = scope
			f := cmd.Flags()
			if f.Changed("poll") {
				d, err := parseDurationOff(poll)
				if err != nil {
					return err
				}
				o.Poll = d
			}
			if f.Changed("debounce") {
				d, err := parseDurationOff(debounce)
				if err != nil {
					return err
				}
				o.Debounce = d
			}
			if f.Changed("auto-merge") {
				o.AutoMerge = autoMerge
			}
			if noPull {
				o.AutoPull = false
			}
			if noNotify {
				o.Notify = false
			}
			o.Yes = yes
			return s.Watch(cmd.Context(), o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&poll, "poll", "", "remote poll interval, e.g. 30s (off to disable)")
	f.StringVar(&debounce, "debounce", "", "wait this long after the last local change, e.g. 500ms")
	f.StringVar(&autoMerge, "auto-merge", "", "conflicts: true (merge if clean), false (only warn), ask")
	f.BoolVar(&noPull, "no-pull", false, "only report remote changes, don't download them")
	f.BoolVar(&noNotify, "no-notify", false, "no desktop notifications")
	f.BoolVarP(&yes, "yes", "y", false, "propagate deletes without asking")
	cmd.RegisterFlagCompletionFunc("auto-merge", cobra.FixedCompletions([]string{"true", "false", "ask"}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}
