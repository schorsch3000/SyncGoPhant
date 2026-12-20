package cli

import (
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/schorsch3000/SyncGoPhant/internal/helper"
)

// The sgp version is the helper version: both are released together and
// must match (see helper.Version).

// buildCommit returns the VCS revision the binary was built from, with a
// "-dirty" suffix for uncommitted changes, or "" if unknown.
func buildCommit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev != "" && dirty {
		rev += "-dirty"
	}
	return rev
}

func versionLine() string {
	if c := buildCommit(); c != "" {
		return helper.Version + " (" + c + ")"
	}
	return helper.Version
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the sgp version (the helper version it installs) and build details",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Printf("sgp %s\n", helper.Version)
			if c := buildCommit(); c != "" {
				fmt.Printf("commit            %s\n", c)
			}
			fmt.Printf("helper            %s (update protocols %v)\n", helper.Version, helper.UpdateProtocols)
			fmt.Printf("go                %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
			return nil
		},
	}
}
