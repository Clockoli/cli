package main

import (
	"os"

	"github.com/wakatime/wakatime-cli/internal/clockoli"
)

func main() {
	os.Exit(clockoli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
