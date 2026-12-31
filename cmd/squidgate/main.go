// Command squidgate is a Squid external ACL helper that checks which NetBird
// groups a client is in.
package main

import (
	"io"
	"log"
	"os"

	"github.com/jacobalberty/authgate/internal/membership"
	"github.com/jacobalberty/authgate/internal/netbird"
)

const defaultConfigFile = "squidgate.json"

func main() {
	// Squid puts stderr in its cache.log.
	logger := log.New(os.Stderr, "squidgate: ", 0)
	if err := run(os.Args[1:], os.Stdin, os.Stdout, logger); err != nil {
		logger.Fatal(err)
	}
}

// run answers requests until in is closed. Signals keep their default behaviour
// of ending the process: there is no state to clean up, and a blocked read from
// in could not be cancelled anyway.
func run(args []string, in io.Reader, out io.Writer, logger *log.Logger) error {
	configFile := defaultConfigFile
	if len(args) > 0 {
		configFile = args[0]
	}
	settings, err := loadSettings(configFile)
	if err != nil {
		return err
	}

	client := netbird.NewClient(settings.endpoint, settings.token)
	directory := membership.NewDirectory(client, settings.ttl, logger)
	directory.Preload()

	return newHelper(directory, settings.concurrency, out, logger).serve(in)
}
