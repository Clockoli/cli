package clockoli

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const dailyLabel = "com.clockoli.attribution"

func backgroundPlist(binary, bridge, path string, collect, match time.Duration, extra ...string) string {
	esc := func(v string) string { var b bytes.Buffer; _ = xml.EscapeText(&b, []byte(v)); return b.String() }
	env := ""
	if bridge != "" {
		env = "<key>CLOCKOLI_BRIDGE_DIR</key><string>" + esc(bridge) + "</string>"
	}
	var args strings.Builder
	for _, entry := range extra {
		args.WriteString("<string>" + esc(entry) + "</string>\n")
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>WorkingDirectory</key><string>%s</string>
<key>ProgramArguments</key><array>
<string>%s</string><string>attribution</string><string>background</string><string>tick</string>
<string>--match-every</string><string>%s</string>
%s
</array>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>%s</string>%s</dict>
<key>RunAtLoad</key><true/>
<key>StartInterval</key><integer>%d</integer>
<key>ProcessType</key><string>Background</string>
<key>Umask</key><integer>63</integer>
</dict></plist>
`, dailyLabel, esc(pathpkg.Dir(binary)), esc(binary), match, args.String(), esc(path), env, int(collect.Seconds()))
}

func launchdAttribution(home string) backgroundScheduler {
	file := filepath.Join(home, "Library", "LaunchAgents", dailyLabel+".plist")
	domain := "gui/" + strconv.Itoa(os.Getuid())
	target := domain + "/" + dailyLabel
	command := func(args ...string) error { return exec.Command("/bin/launchctl", args...).Run() }
	return backgroundScheduler{
		status: func() (bool, bool) {
			return fileExists(file), command("print", target) == nil
		},
		resume: func() error {
			if command("print", target) != nil {
				return command("bootstrap", domain, file)
			}
			return nil
		},
		pause: func() error {
			if command("print", target) == nil {
				return command("bootout", target)
			}
			return nil
		},
		enable: func(job backgroundJob) error {
			path := strings.Join([]string{filepath.Dir(job.provider), "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":")
			body := backgroundPlist(job.binary, os.Getenv("CLOCKOLI_BRIDGE_DIR"), path, job.collect, job.match, job.extra...)
			if err := writeSchedulerFile(file, body); err != nil {
				return err
			}
			if err := command("bootstrap", domain, file); err != nil {
				_ = os.Remove(file)
				return errors.New("cannot load the Clockoli LaunchAgent")
			}
			return nil
		},
		disable: func() error {
			if command("print", target) == nil {
				if err := command("bootout", target); err != nil {
					return errors.New("cannot unload the Clockoli LaunchAgent")
				}
			}
			return removeSchedulerFile(file)
		},
	}
}
