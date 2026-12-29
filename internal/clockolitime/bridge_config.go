package clockolitime

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/Clockoli/cli/internal/privatefs"
)

const bridgeConfigFile = "bridge-config.json"
const bridgeConfigLimit = 16 << 10

type bridgeConfig struct {
	Version   int    `json:"version"`
	Directory string `json:"directory"`
}

func DefaultBridgeDirectory() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", errBridgeRequest
	}
	return filepath.Join(base, "clockoli", "bridge"), nil
}

func validBridgeDirectory(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Base(path) == "bridge"
}

// BridgeDirectory resolves the per-process override, then the saved choice,
// then the legacy default. Configured reports whether a choice already exists.
func BridgeDirectory() (path string, configured bool, err error) {
	if path, found := os.LookupEnv("CLOCKOLI_BRIDGE_DIR"); found {
		if !validBridgeDirectory(path) {
			return "", true, errBridgeRequest
		}
		return path, true, nil
	}
	path, err = DefaultBridgeDirectory()
	if err != nil {
		return "", false, err
	}
	parent := filepath.Dir(path)
	name := filepath.Join(parent, bridgeConfigFile)
	if _, err := os.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return path, false, nil
	} else if err != nil {
		return "", false, errBridgeRequest
	}
	root, err := authorizedRoot(parent)
	if err != nil {
		return "", false, errBridgeRequest
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || privatefs.Perm(parent, info) != 0700 {
		return "", false, errBridgeRequest
	}
	file, err := checkedFile(root, bridgeConfigFile, name)
	if err != nil {
		return "", false, errBridgeRequest
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || privatefs.Perm(name, info) != 0600 || info.Size() > bridgeConfigLimit {
		return "", false, errBridgeRequest
	}
	raw, err := io.ReadAll(io.LimitReader(file, bridgeConfigLimit+1))
	if err != nil || len(raw) > bridgeConfigLimit {
		return "", false, errBridgeRequest
	}
	var config bridgeConfig
	if json.Unmarshal(raw, &config) != nil || config.Version != 1 || !validBridgeDirectory(config.Directory) {
		return "", false, errBridgeRequest
	}
	return config.Directory, true, nil
}

// SaveBridgeDirectory validates the same private directories as the transport
// before saving a local setting. It does not contact Chrome or create a request.
func SaveBridgeDirectory(path string) error {
	if !validBridgeDirectory(path) {
		return errBridgeRequest
	}
	body, err := json.Marshal(bridgeConfig{Version: 1, Directory: path})
	if err != nil || len(body)+1 > bridgeConfigLimit {
		return errBridgeRequest
	}
	defaultPath, err := DefaultBridgeDirectory()
	if err != nil {
		return err
	}
	configParent := filepath.Dir(defaultPath)
	base := filepath.Dir(configParent)
	if err := privatefs.MkdirAll(base, 0700); err != nil {
		return errBridgeRequest
	}
	config, err := authorizedRoot(base)
	if err != nil {
		return errBridgeRequest
	}
	defer config.Close()
	root, err := bridgePrivateChild(config, "clockoli")
	if err != nil {
		return err
	}
	defer root.Close()

	parent, err := authorizedRoot(filepath.Dir(path))
	if err != nil {
		return errBridgeRequest
	}
	defer parent.Close()
	info, err := parent.Stat(".")
	if err != nil || privatefs.Perm(parent.Name(), info) != 0700 {
		return errBridgeRequest
	}
	bridge, err := bridgePrivateChild(parent, "bridge")
	if err != nil {
		return err
	}
	defer bridge.Close()
	if err := bridgeSyncDir(parent); err != nil {
		return err
	}

	file, err := os.CreateTemp(root.Name(), ".bridge-config-*")
	if err != nil {
		return errBridgeRequest
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(append(body, '\n')); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil || privatefs.Replace(file.Name(), filepath.Join(root.Name(), bridgeConfigFile)) != nil {
		return errBridgeRequest
	}
	return bridgeSyncDir(root)
}
