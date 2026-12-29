package clockoli

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/privatefs"
)

type backgroundJob struct {
	binary, provider string
	collect, match   time.Duration
	extra            []string
}

type backgroundScheduler struct {
	status  func() (installed, loaded bool)
	runtime func() schedulerRuntime
	enable  func(backgroundJob) error
	disable func() error
	resume  func() error
	pause   func() error
}

type schedulerRuntime struct {
	loaded, active, failed bool
	interval               time.Duration
}

func localBackgroundScheduler(root string) (backgroundScheduler, error) {
	switch runtime.GOOS {
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return backgroundScheduler{}, err
		}
		return launchdAttribution(home), nil
	case "linux":
		dir, err := os.UserConfigDir()
		if err != nil {
			return backgroundScheduler{}, err
		}
		return systemdAttribution(filepath.Join(dir, "systemd", "user")), nil
	case "windows":
		return windowsAttribution(root)
	default:
		return backgroundScheduler{}, errors.New("automatic attribution is unavailable on this operating system")
	}
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func writeSchedulerFile(path, contents string) error {
	if err := privatefs.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return errors.New("a Clockoli background job already exists; disable it before changing its schedule")
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(contents)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

func removeSchedulerFile(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Export only discovery/configuration paths. Credentials and arbitrary shell
// variables continue to come from the ordinary local provider authorization.
var scheduledEnvironmentKeys = []string{
	"PATH", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "APPDATA", "LOCALAPPDATA",
	"CODEX_HOME", "CLAUDE_CONFIG_DIR", "HERMES_HOME", "OPENCODE_DATA_DIR", "OPENCODE_DB_PREFIX", "CLOCKOLI_BRIDGE_DIR",
}

const scheduledEnvironmentLimit = 16 << 10

func (job backgroundJob) schedulerArgs() ([]string, error) {
	env := map[string]string{}
	for _, key := range scheduledEnvironmentKeys {
		if value, found := os.LookupEnv(key); found {
			env[key] = value
		}
	}
	wire, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	encoded := base64.RawURLEncoding.EncodeToString(wire)
	if len(encoded) > scheduledEnvironmentLimit {
		return nil, errors.New("background path settings exceed the scheduler limit")
	}
	args := []string{"attribution", "background", "tick", "--match-every", job.match.String(), "--scheduled-env", encoded}
	return append(args, job.extra...), nil
}

func applyScheduledEnvironment(encoded string) (func(), error) {
	invalid := errors.New("invalid background path settings")
	if len(encoded) > scheduledEnvironmentLimit {
		return nil, invalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, invalid
	}
	var settings map[string]string
	if json.Unmarshal(raw, &settings) != nil || settings == nil {
		return nil, invalid
	}
	allowed := map[string]bool{}
	for _, key := range scheduledEnvironmentKeys {
		allowed[key] = true
	}
	for key, value := range settings {
		if !allowed[key] || strings.ContainsRune(value, 0) {
			return nil, invalid
		}
	}
	old := map[string]string{}
	var previouslyMissing []string
	restore := func() {
		for k, v := range old {
			_ = os.Setenv(k, v)
		}
		for _, k := range previouslyMissing {
			_ = os.Unsetenv(k)
		}
	}
	for key, value := range settings {
		if before, exists := os.LookupEnv(key); exists {
			old[key] = before
		} else {
			previouslyMissing = append(previouslyMissing, key)
		}
		if err := os.Setenv(key, value); err != nil {
			restore()
			return nil, fmt.Errorf("could not apply background path setting: %w", err)
		}
	}
	return restore, nil
}
