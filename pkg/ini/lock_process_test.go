package ini

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestConfigWriterProcessHelper(t *testing.T) {
	if os.Getenv("CLOCKOLI_CONFIG_HELPER") != "1" {
		return
	}
	path := os.Getenv("CLOCKOLI_CONFIG_PATH")
	key := os.Getenv("CLOCKOLI_CONFIG_KEY")
	for i := 0; i < 12; i++ {
		writer, err := NewWriter(context.Background(), viper.New(), func(context.Context, *viper.Viper) (string, error) { return path, nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.Write(context.Background(), "internal", map[string]string{key: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
		read := viper.New()
		if err := ReadInConfig(read, path); err != nil {
			t.Fatal(err)
		}
		if read.GetString("internal."+key) == "" {
			t.Fatal("missing persisted value")
		}
	}
}

func TestConfigConcurrentProcessesPreserveKeys(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, "internal.cfg")
	cmds := make([]*exec.Cmd, 3)
	for i := range cmds {
		key := fmt.Sprintf("process%d", i)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConfigWriterProcessHelper$")
		otherHome := filepath.Join(home, key)
		if err := os.Mkdir(otherHome, 0o700); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(os.Environ(), "CLOCKOLI_CONFIG_HELPER=1", "CLOCKOLI_CONFIG_PATH="+path, "CLOCKOLI_CONFIG_KEY="+key,
			"HOME="+otherHome, "USERPROFILE="+otherHome, "XDG_CONFIG_HOME="+otherHome)
		cmds[i] = cmd
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for _, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper: %v (context: %v)", err, ctx.Err())
		}
	}
	v := viper.New()
	if err := ReadInConfig(v, path); err != nil {
		t.Fatal(err)
	}
	for i := range cmds {
		if got := v.GetString(fmt.Sprintf("internal.process%d", i)); got != "11" {
			t.Fatalf("process %d value: %q", i, got)
		}
	}
	locks, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range locks {
		if strings.HasPrefix(entry.Name(), ".clockoli-config-") && strings.HasSuffix(entry.Name(), ".lock") {
			t.Fatalf("config directory dirtied by lockfile: %s", entry.Name())
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".wakatime", "config.lock")); !os.IsNotExist(err) {
		t.Fatalf("unexpected WakaTime lock: %v", err)
	}
}
