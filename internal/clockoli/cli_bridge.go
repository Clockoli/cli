package clockoli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Clockoli/cli/internal/clockolitime"
	"github.com/mattn/go-isatty"
)

const bridgeSetupUsage = "Usage: clockoli attribution bridge setup [ABSOLUTE_BRIDGE_PATH]"

func interactiveBridgeInput() bool {
	return isatty.IsTerminal(os.Stdin.Fd()) || isatty.IsCygwinTerminal(os.Stdin.Fd())
}

func ensureInteractiveBridge(diag io.Writer) bool {
	if !interactiveBridgeInput() {
		return true
	}
	_, configured, err := clockolitime.BridgeDirectory()
	if err != nil {
		fmt.Fprintln(diag, "Unable to read the bridge setting. Use clockoli attribution bridge setup to set the folder, or check CLOCKOLI_BRIDGE_DIR.")
		return false
	}
	return configured || configureBridge(os.Stdin, "", diag)
}

func runBridgeSetup(args []string, diag io.Writer) int {
	if len(args) < 1 || args[0] != "setup" || len(args) > 2 {
		fmt.Fprintln(diag, bridgeSetupUsage)
		return 2
	}
	path := ""
	if len(args) == 2 {
		path = args[1]
	} else if !interactiveBridgeInput() {
		fmt.Fprintln(diag, bridgeSetupUsage)
		return 2
	}
	if !configureBridge(os.Stdin, path, diag) {
		return 1
	}
	return 0
}

func configureBridge(input io.Reader, path string, diag io.Writer) bool {
	if path == "" {
		def, err := clockolitime.DefaultBridgeDirectory()
		if err != nil {
			fmt.Fprintln(diag, "Unable to resolve the default Clockoli bridge folder.")
			return false
		}
		fmt.Fprintf(diag, "Clockoli bridge folder [%s]\nPress Enter to use the default or enter an absolute path ending in bridge: ", def)
		line, err := bufio.NewReaderSize(input, 16<<10).ReadSlice('\n')
		if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
			fmt.Fprintln(diag, "Bridge setup cancelled or the path could not be read.")
			return false
		}
		path = strings.TrimSpace(string(line))
		if path == "" {
			path = def
		}
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintln(diag, "Unable to resolve the home directory.")
			return false
		}
		path = filepath.Join(home, filepath.FromSlash(path[2:]))
	}
	if err := clockolitime.SaveBridgeDirectory(path); err != nil {
		fmt.Fprintln(diag, "Unable to save the bridge folder. Use an absolute path ending in bridge inside a private (0700) directory.")
		return false
	}
	fmt.Fprintf(diag, "Saved bridge folder: %s\nIn Chrome, open Clockoli → Settings → Clockoli CLI bridge → Select bridge folder, then choose this folder.\n", path)
	if override, ok := os.LookupEnv("CLOCKOLI_BRIDGE_DIR"); ok && override != path {
		fmt.Fprintln(diag, "CLOCKOLI_BRIDGE_DIR still overrides the saved folder for this process.")
	}
	return true
}
