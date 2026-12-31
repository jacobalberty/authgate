package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/jacobalberty/authgate/internal/client/peers"
)

func main() {
	if err := start(context.Background(), os.Stdin, os.Stdout, os.Stderr, os.Args[1:]); err != nil {
		panic(err)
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

// loadConfig loads the configuration for the NetBird API client.
func loadConfig(filen string) (*Config, error) {
	// Load our config from the json in the file
	if filen == "" {
		return nil, fmt.Errorf("config file name is empty")
	}
	if _, err := os.Stat(filen); os.IsNotExist(err) {
		return nil, fmt.Errorf("config file %s does not exist", filen)
	}

	file, err := os.Open(filen)
	if err != nil {
		return nil, fmt.Errorf("error opening config file %s: %w", filen, err)
	}
	defer file.Close()
	var config Config
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&config); err != nil {
		return nil, fmt.Errorf("error decoding config file %s: %w", filen, err)
	}

	return &config, nil

}

type Config struct {
	RootEndpoint string `json:"root_endpoint"`
	Token        string `json:"token"`
}
