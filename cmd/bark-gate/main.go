// Command bark-gate is a push gateway in front of bark-server.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/d0u9/bark-gate/internal/config"
)

func main() {
	path := flag.String("config", "", "configuration file (required)")
	check := flag.Bool("check", false, "validate the configuration and exit")
	flag.Parse()
	if *path == "" {
		fmt.Fprintln(os.Stderr, "bark-gate: -config is required")
		os.Exit(2)
	}

	f, err := os.Open(*path)
	if err == nil {
		_, err = config.Load(f)
		f.Close()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "bark-gate: %v\n", err)
		os.Exit(1)
	}
	if *check {
		fmt.Println("configuration ok")
		return
	}
	fmt.Fprintln(os.Stderr, "bark-gate: serving is not implemented yet")
	os.Exit(1)
}
