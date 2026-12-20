// Command sgp is the SyncGoPhant CLI.
package main

import (
	"os"

	"syncgophant/internal/cli"
)

func main() {
	os.Exit(cli.Execute())
}
