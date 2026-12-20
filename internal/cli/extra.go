package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/ignore"
)

func newProbeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "probe",
		Short: "Check firewall/proxy behavior and request size limits, remember the results",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSyncer()
			if err != nil {
				return err
			}
			return s.Probe(cmd.Context(), s.Out)
		},
	}
}

func newRulesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rules [paths...]",
		Short: "Show the mode rules, or the effective mode of paths",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadProject()
			if err != nil {
				return err
			}
			m, err := p.Matcher()
			if err != nil {
				return err
			}
			if len(args) == 0 {
				if len(p.Config.Rules) == 0 {
					fmt.Println("no rules: everything is synced in both directions (mode sync)")
					return nil
				}
				for i, r := range p.Config.Rules {
					mode := r.Mode
					if mode == "" {
						mode = ignore.ModeSync
					}
					fmt.Printf("rules[%d]  %-10s %s\n", i, mode, r.Path)
				}
				return nil
			}
			rels, err := relArgs(p, args)
			if err != nil {
				return err
			}
			for i, rel := range rels {
				mode, idx := m.Mode(rel, isDirMatch(p.Abs(rel)))
				if m.Ignored(rel, isDirMatch(p.Abs(rel))) {
					mode = ignore.ModeIgnore
				}
				src, pat := m.RuleSource(idx)
				if idx < 0 {
					src, pat = "default", ""
				}
				fmt.Printf("%-40s %-10s %s %s\n", args[i], mode, src, pat)
			}
			return nil
		},
	}
}
