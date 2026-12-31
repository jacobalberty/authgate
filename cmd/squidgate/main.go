package main

import (
	"fmt"
	"io"
	"os"

	"github.com/jacobalberty/authgate/internal/client/peers"
)

func main() {
	if err := start(os.Stdin, os.Stdout, os.Stderr, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "squidgate:", err)
		os.Exit(1)
	}
}

// start runs the helper until in is closed. Signals keep their default
// behaviour of ending the process: there is no state to clean up, and a
// blocked read from in could not be cancelled anyway.
func start(in io.Reader, out, errOut io.Writer, args []string) error {
	// Default filename for the configuration file
	// This can be overridden by passing a filename as the first argument
	filename := "squidgate.json"

	if len(args) > 0 {
		filename = args[0]
	}

	// Load the configuration from the specified file
	config, err := loadConfig(filename)
	if err != nil {
		return err
	}

	h := &helper{concurrent: config.Concurrency, out: out, errOut: errOut}
	h.dir, err = peers.NewDirectory(config.RootEndpoint, config.Token, config.refreshInterval(), h.logf)
	if err != nil {
		return err
	}
	return h.serve(in)
}
