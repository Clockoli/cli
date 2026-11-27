package main

import (
	"os"

	"github.com/Clockoli/cli/internal/clockoli"
)

func main() {
	os.Exit(clockoli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
