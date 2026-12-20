// Command sgp is the SyncGoPhant CLI.
package main

import (
	"os"

	"github.com/schorsch3000/SyncGoPhant/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
