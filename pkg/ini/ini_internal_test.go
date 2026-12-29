package ini

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInternalHelpers(t *testing.T) {
	assert.Equal(t, "settings.api_key", sectionKey("settings", "api_key"))
	assert.Equal(t, "api_key", sectionKey("DEFAULT", "api_key"))

	sanitized := string(sanitizeMalformedSections([]byte("[good]\na=1\n[bad\nb=2\n[other]\nc=3")))
	assert.Contains(t, sanitized, "[good]")
	assert.NotContains(t, sanitized, "[bad")
	assert.Contains(t, sanitized, "[other]")

	missing := filepath.Join(t.TempDir(), "missing.cfg")
	assert.False(t, fileExists(missing))
	require.NoError(t, os.WriteFile(missing, []byte("x"), 0600))
	assert.True(t, fileExists(missing))
}

func TestSalvageConfigBranches(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "wakatime.cfg")
	require.NoError(t, os.WriteFile(tmp, []byte("[settings]\napi_key = value\x00\n[broken\nignored = true\n"), 0600))

	v := viper.New()
	require.NoError(t, salvageConfig(v, tmp))
	assert.Equal(t, "value", v.GetString("settings.api_key"))
	assert.Empty(t, v.GetString("broken.ignored"))

	err := salvageConfig(v, filepath.Join(t.TempDir(), "missing.cfg"))
	require.Error(t, err)
}

func TestWriteDoesNotProceedWithoutLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "internal.cfg")
	original := []byte("[internal]\nexisting = keep\n")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	writer, err := NewWriter(t.Context(), viper.New(), func(context.Context, *viper.Viper) (string, error) {
		return path, nil
	})
	require.NoError(t, err)
	lock, err := acquireConfigLock(t.Context(), path)
	require.NoError(t, err)

	defer lock.Release()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorContains(t, writer.Write(ctx, "internal", map[string]string{"new": "value"}), "config mutex")

	actual, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, actual)
}

func TestReadInConfigContextCancelsWhileLockHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.cfg")
	require.NoError(t, os.WriteFile(path, []byte("[internal]\nstate = present\n"), 0o600))
	lock, err := acquireConfigLock(t.Context(), path)
	require.NoError(t, err)
	defer lock.Release()

	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	v := viper.New()
	err = ReadInConfigContext(ctx, v, path)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, v.GetString("internal.state"))
}

func TestConfigLockSamePathDifferentHomes(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.cfg")
	t.Setenv("HOME", filepath.Join(root, "home-a"))
	t.Setenv("USERPROFILE", filepath.Join(root, "home-a"))
	first, err := acquireConfigLock(t.Context(), path)
	require.NoError(t, err)
	defer first.Release()
	t.Setenv("HOME", filepath.Join(root, "home-b"))
	t.Setenv("USERPROFILE", filepath.Join(root, "home-b"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	second, err := acquireConfigLock(ctx, path)
	assert.Nil(t, second)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}
