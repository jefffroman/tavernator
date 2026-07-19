// Command tavernator serves random fantasy tavern names and keeps itself
// up to date.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/jefffroman/tavernator/internal/version"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "tavernator:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout *os.File) error {
	fs := flag.NewFlagSet("tavernator", flag.ContinueOnError)
	fs.SetOutput(stdout)

	// selfcheck is the pre-flight gate: before swapping in a newly downloaded
	// binary, the running process executes the staged one with this flag and
	// requires a clean exit reporting the expected version. It catches a wrong
	// architecture, a missing shared library, or a binary the kernel refuses to
	// exec — turning a bricked client into a merely rejected update.
	selfcheck := fs.Bool("selfcheck", false, "print build identity as JSON and exit; used to validate a staged binary")
	showVersion := fs.Bool("version", false, "print version and exit")

	if err := fs.Parse(args); err != nil {
		return err
	}

	info := version.Get()

	switch {
	case *selfcheck:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(info)
	case *showVersion:
		fmt.Fprintln(stdout, info)
		return nil
	}

	// The HTTP server lands in the next phase.
	fmt.Fprintln(stdout, info)
	return nil
}
