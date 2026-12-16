// Command schedguard audits every schedule in a repository for
// daylight-saving and overlap hazards.
package main

import (
	"os"

	"github.com/Bloby22/schedguard/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
