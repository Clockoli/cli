package clockoli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackgroundSystemdUnitUsesDirectTick(t *testing.T) {
	job := backgroundJob{
		binary: "/home/developer %n/music $files/clockoli", collect: 3 * time.Minute,
		match: 30 * time.Minute, extra: []string{"--context-depth", "4"},
	}
	service, timer, err := backgroundSystemdUnits(job)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`ExecStart=":/home/developer %%n/music $files/clockoli"`,
		`"attribution" "background" "tick"`, `"--match-every" "30m0s"`, `"--context-depth" "4"`} {
		if !strings.Contains(service, part) {
			t.Fatalf("missing %q from service: %s", part, service)
		}
	}
	if !strings.Contains(timer, "OnActiveSec=1s\nOnUnitInactiveSec=180s\n") ||
		!strings.Contains(timer, "WantedBy=timers.target\n") || strings.Contains(service, "--consent-history") {
		t.Fatalf("unexpected timer or consent behavior: %s", timer)
	}
}

func TestBackgroundSystemdUserJobRollbackAndDisable(t *testing.T) {
	dir := t.TempDir()
	timer := filepath.Join(dir, systemdTimer)
	service := filepath.Join(dir, systemdService)
	started, fail := false, true
	scheduler := systemdUserJob(dir, func(args ...string) error {
		switch strings.Join(args, " ") {
		case "show-environment", "daemon-reload":
			return nil
		case "enable --now " + systemdTimer:
			if !fileExists(timer) || !fileExists(service) {
				t.Fatal("timer enabled before writing its units")
			}
			if fail {
				return errors.New("synthetic start failure")
			}
			started = true
		case "is-active --quiet " + systemdTimer:
			if !started {
				return errors.New("inactive timer")
			}
		case "disable --now " + systemdTimer:
			started = false
		default:
			t.Fatalf("unexpected systemctl operation: %v", args)
		}
		return nil
	})
	job := backgroundJob{binary: "/bin/clockoli", collect: 3 * time.Minute, match: 30 * time.Minute}
	if err := scheduler.enable(job); err == nil || fileExists(timer) || fileExists(service) {
		t.Fatalf("failed enable left units behind: %v", err)
	}
	fail = false
	if err := scheduler.enable(job); err != nil {
		t.Fatal(err)
	}
	if installed, loaded := scheduler.status(); !installed || !loaded {
		t.Fatal("scheduler status failed to report the running timer")
	}
	if err := scheduler.enable(job); err == nil {
		t.Fatal("scheduler overwrote an existing job")
	}
	if err := scheduler.disable(); err != nil || fileExists(timer) || fileExists(service) || started {
		t.Fatalf("disable left the timer active: %v", err)
	}
}

func TestBackgroundWindowsTaskRunsAsCurrentUser(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "тест & app", "clockoli.exe")
	job := backgroundJob{binary: executable, collect: 3 * time.Minute, match: 30 * time.Minute}
	sid := "S-1-5-21-1-2-3-1234"
	now := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	body, err := backgroundWindowsTask(job, sid, now)
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		Principal struct {
			UserID    string `xml:"UserId"`
			LogonType string
			RunLevel  string
		} `xml:"Principals>Principal"`
		Interval   string `xml:"Triggers>TimeTrigger>Repetition>Interval"`
		Start      string `xml:"Triggers>TimeTrigger>StartBoundary"`
		LogonUser  string `xml:"Triggers>LogonTrigger>UserId"`
		Overlap    string `xml:"Settings>MultipleInstancesPolicy"`
		Command    string `xml:"Actions>Exec>Command"`
		Arguments  string `xml:"Actions>Exec>Arguments"`
		WorkingDir string `xml:"Actions>Exec>WorkingDirectory"`
	}
	if err := xml.Unmarshal([]byte(body), &task); err != nil {
		t.Fatal(err)
	}
	if task.Principal.UserID != sid || task.Principal.LogonType != "InteractiveToken" ||
		task.Principal.RunLevel != "LeastPrivilege" || task.LogonUser != sid || task.Interval != "PT180S" ||
		task.Start != "2026-10-01T00:03:00Z" || task.Overlap != "IgnoreNew" || task.Command != executable ||
		task.WorkingDir != filepath.Dir(executable) || !strings.HasPrefix(task.Arguments, "attribution background tick --match-every 30m0s ") ||
		strings.Contains(task.Arguments, "--consent-history") {
		t.Fatalf("unexpected Task Scheduler action or scope: %+v", task)
	}

	disabled := strings.ReplaceAll(body, "<Enabled>true</Enabled>", "<Enabled>false</Enabled>")
	file := windowsTaskFile(body)
	expected := strings.Replace(body, `encoding="UTF-8"`, `encoding="UTF-16"`, 1)
	if !bytes.HasPrefix(file, []byte{0xff, 0xfe}) || string(windowsTaskOutput(file)) != expected {
		t.Fatal("Task Scheduler XML is not UTF-16LE with its matching declaration")
	}
	if !windowsTaskEnabled(file) || windowsTaskEnabled(windowsTaskFile(disabled)) ||
		windowsTaskEnabled([]byte("scheduler is unavailable")) {
		t.Fatal("unexpected Windows task status")
	}
}

func TestBackgroundScheduledEnvironmentKeepsLocalSettings(t *testing.T) {
	t.Setenv("CLOCKOLI_BRIDGE_DIR", "/configured/with spaces/bridge")
	t.Setenv("CODEX_HOME", "/configured/codex")
	t.Setenv("OPENCODE_DATA_DIR", "/configured/opencode")
	t.Setenv("OPENAI_API_KEY", "credential-should-not-be-in-job")
	args, err := (backgroundJob{match: 30 * time.Minute}).schedulerArgs()
	if err != nil {
		t.Fatal(err)
	}
	encoded := args[len(args)-1]
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || strings.Contains(string(raw), "credential-should-not-be-in-job") {
		t.Fatal("scheduled environment contains a credential or is unreadable")
	}

	t.Setenv("CLOCKOLI_BRIDGE_DIR", "/another/bridge")
	t.Setenv("CODEX_HOME", "/another/codex")
	restore, err := applyScheduledEnvironment(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CLOCKOLI_BRIDGE_DIR") != "/configured/with spaces/bridge" ||
		os.Getenv("CODEX_HOME") != "/configured/codex" ||
		os.Getenv("OPENCODE_DATA_DIR") != "/configured/opencode" {
		t.Fatal("the background job lost its configured discovery or bridge path")
	}
	restore()
	if os.Getenv("CLOCKOLI_BRIDGE_DIR") != "/another/bridge" || os.Getenv("CODEX_HOME") != "/another/codex" {
		t.Fatal("background environment leaked into the caller")
	}
	bad, _ := json.Marshal(map[string]string{"CLOCKOLI_BRIDGE_DIR": "/invalid/bridge", "OPENAI_API_KEY": "anything"})
	if _, err := applyScheduledEnvironment(base64.RawURLEncoding.EncodeToString(bad)); err == nil ||
		os.Getenv("CLOCKOLI_BRIDGE_DIR") != "/another/bridge" {
		t.Fatal("invalid configuration was partially applied")
	}
}
