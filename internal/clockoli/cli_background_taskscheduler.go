package clockoli

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
)

func windowsAttribution(root string) (backgroundScheduler, error) {
	user, err := user.Current()
	if err != nil || !strings.HasPrefix(user.Uid, "S-1-") {
		return backgroundScheduler{}, errors.New("cannot resolve the current Windows user for Task Scheduler")
	}
	systemRoot := os.Getenv("SystemRoot")
	if !filepath.IsAbs(systemRoot) {
		return backgroundScheduler{}, errors.New("cannot locate Windows Task Scheduler")
	}
	executable := filepath.Join(systemRoot, "System32", "schtasks.exe")
	task := "Clockoli-Attribution-" + user.Uid
	query := func() (installed, enabled bool) {
		raw, err := exec.Command(executable, "/Query", "/TN", task, "/XML").Output()
		if err != nil {
			return false, false
		}
		return true, windowsTaskEnabled(raw)
	}
	remove := func() error {
		return exec.Command(executable, "/Delete", "/TN", task, "/F").Run()
	}
	return backgroundScheduler{
		status: query,
		resume: func() error {
			if err := exec.Command(executable, "/Change", "/TN", task, "/Enable").Run(); err != nil {
				return err
			}
			return exec.Command(executable, "/Run", "/TN", task).Run()
		},
		pause: func() error {
			if installed, active := query(); installed && active {
				return exec.Command(executable, "/Change", "/TN", task, "/Disable").Run()
			}
			return nil
		},
		enable: func(job backgroundJob) error {
			if installed, _ := query(); installed {
				return errors.New("a Clockoli background job already exists; disable it before changing its schedule")
			}
			body, err := backgroundWindowsTask(job, user.Uid, time.Now())
			if err != nil {
				return err
			}
			file, err := os.CreateTemp(root, "clockoli-task-*.xml")
			if err != nil {
				return err
			}
			defer os.Remove(file.Name())
			_, err = file.Write(windowsTaskFile(body))
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				return err
			}
			if output, err := exec.Command(executable, "/Create", "/TN", task, "/XML", file.Name()).CombinedOutput(); err != nil {
				return windowsTaskError("cannot register the Clockoli task for the current Windows user", output, err)
			}
			if output, err := exec.Command(executable, "/Run", "/TN", task).CombinedOutput(); err != nil {
				_ = remove()
				return windowsTaskError("cannot start the Clockoli Windows task", output, err)
			}
			return nil
		},
		disable: func() error {
			if installed, _ := query(); installed {
				return remove()
			}
			return nil
		},
	}, nil
}

// schtasks reads the task definition as UTF-16. Supplying a UTF-8
// declaration with UTF-8 bytes makes its parser reject the definition.
func windowsTaskFile(xml string) []byte {
	xml = strings.Replace(xml, `encoding="UTF-8"`, `encoding="UTF-16"`, 1)
	words := utf16.Encode([]rune(xml))
	raw := make([]byte, 0, 2+2*len(words))
	raw = append(raw, 0xff, 0xfe)
	for _, word := range words {
		raw = binary.LittleEndian.AppendUint16(raw, word)
	}
	return raw
}

func windowsTaskError(message string, raw []byte, err error) error {
	detail := strings.TrimSpace(strings.ToValidUTF8(string(windowsTaskOutput(raw)), "�"))
	if detail == "" {
		return fmt.Errorf("%s: %w", message, err)
	}
	return fmt.Errorf("%s: %s", message, detail)
}

func windowsTaskOutput(raw []byte) []byte {
	// schtasks can emit a UTF-16LE BOM or unmarked UTF-16LE.
	if len(raw) >= 2 && (bytes.HasPrefix(raw, []byte{0xff, 0xfe}) || raw[1] == 0) {
		raw = bytes.TrimPrefix(raw, []byte{0xff, 0xfe})
		words := make([]uint16, len(raw)/2)
		for i := range words {
			words[i] = binary.LittleEndian.Uint16(raw[2*i:])
		}
		raw = []byte(string(utf16.Decode(words)))
	}
	return bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
}

func windowsTaskEnabled(raw []byte) bool {
	// The input is UTF-8 now, regardless of the original XML declaration.
	raw = bytes.TrimSpace(windowsTaskOutput(raw))
	if bytes.HasPrefix(raw, []byte("<?xml")) {
		if end := bytes.Index(raw, []byte("?>")); end != -1 {
			raw = raw[end+2:]
		}
	}
	var task struct {
		XMLName xml.Name `xml:"Task"`
		Enabled *bool    `xml:"Settings>Enabled"`
	}
	return xml.Unmarshal(raw, &task) == nil && (task.Enabled == nil || *task.Enabled)
}

func backgroundWindowsTask(job backgroundJob, sid string, now time.Time) (string, error) {
	args, err := job.schedulerArgs()
	if err != nil {
		return "", err
	}
	escape := func(value string) string {
		var buf bytes.Buffer
		_ = xml.EscapeText(&buf, []byte(value))
		return buf.String()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.3" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>Clockoli activity synchronization</Description></RegistrationInfo>
  <Triggers>
    <TimeTrigger>
      <Enabled>true</Enabled>
      <StartBoundary>%s</StartBoundary>
      <Repetition><Interval>PT%dS</Interval></Repetition>
    </TimeTrigger>
    <LogonTrigger><Enabled>true</Enabled><UserId>%s</UserId></LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="ClockoliUser">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <StartWhenAvailable>true</StartWhenAvailable>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="ClockoliUser">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s</Arguments>
      <WorkingDirectory>%s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
`, now.Add(job.collect).UTC().Format(time.RFC3339), int(job.collect.Seconds()), escape(sid), escape(sid),
		escape(job.binary), escape(strings.Join(args, " ")), escape(filepath.Dir(job.binary))), nil
}
