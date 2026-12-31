package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/jacobalberty/authgate/internal/client/peers"
)

func main() {
	if err := start(context.Background(), os.Stdin, os.Stdout, os.Stderr, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "squidgate:", err)
		os.Exit(1)
	}
}

// start runs the helper until in is closed. Signals keep their default
// behaviour of ending the process: there is no state to clean up, and a
// blocked read from in could not be cancelled anyway.
func start(ctx context.Context, in io.Reader, out, errOut io.Writer, args []string) error {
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

	nb, err := peers.New(config.RootEndpoint, config.Token)
	if err != nil {
		return err
	}

	return serve(ctx, in, out, errOut, nb)
}
