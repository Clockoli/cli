package clockoli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const systemdService = "clockoli-attribution.service"
const systemdTimer = "clockoli-attribution.timer"

func systemdAttribution(dir string) backgroundScheduler {
	return systemdUserJob(dir, func(args ...string) error {
		return exec.Command("systemctl", append([]string{"--user"}, args...)...).Run()
	})
}

func systemdUserJob(dir string, command func(...string) error) backgroundScheduler {
	service, timer := filepath.Join(dir, systemdService), filepath.Join(dir, systemdTimer)
	return backgroundScheduler{
		status: func() (bool, bool) {
			return fileExists(timer), command("is-active", "--quiet", systemdTimer) == nil
		},
		resume: func() error { return command("enable", "--now", systemdTimer) },
		pause: func() error {
			if fileExists(timer) {
				return command("disable", "--now", systemdTimer)
			}
			return nil
		},
		enable: func(job backgroundJob) error {
			if err := command("show-environment"); err != nil {
				return errors.New("automatic attribution on Linux requires a running systemd user session")
			}
			serviceBody, timerBody, err := backgroundSystemdUnits(job)
			if err != nil {
				return err
			}
			if err = writeSchedulerFile(service, serviceBody); err != nil {
				return err
			}
			if err = writeSchedulerFile(timer, timerBody); err != nil {
				_ = os.Remove(service)
				return err
			}
			if err = command("daemon-reload"); err == nil {
				err = command("enable", "--now", systemdTimer)
			}
			if err != nil {
				_ = command("disable", "--now", systemdTimer)
				_ = os.Remove(timer)
				_ = os.Remove(service)
				_ = command("daemon-reload")
				return errors.New("cannot enable the Clockoli user timer")
			}
			return nil
		},
		disable: func() error {
			if !fileExists(timer) && !fileExists(service) {
				return nil
			}
			if fileExists(timer) {
				if err := command("disable", "--now", systemdTimer); err != nil {
					return errors.New("cannot stop the Clockoli user timer")
				}
			}
			if err := errors.Join(removeSchedulerFile(timer), removeSchedulerFile(service)); err != nil {
				return err
			}
			if err := command("daemon-reload"); err != nil {
				return errors.New("cannot reload the systemd user session")
			}
			return nil
		},
	}
}

func backgroundSystemdUnits(job backgroundJob) (service, timer string, err error) {
	args, err := job.schedulerArgs()
	if err != nil {
		return "", "", err
	}
	// ":" disables variable expansion, while "%%" makes specifiers literal.
	// Arguments are passed directly to the binary without invoking a shell.
	words := append([]string{":" + job.binary}, args...)
	for i := range words {
		words[i] = strconv.Quote(strings.ReplaceAll(words[i], "%", "%%"))
	}
	service = "[Unit]\nDescription=Clockoli activity synchronization\n\n[Service]\n" +
		"Type=oneshot\nUMask=0077\nExecStart=" + strings.Join(words, " ") + "\n"
	timer = fmt.Sprintf("[Unit]\nDescription=Clockoli activity synchronization timer\n\n[Timer]\n"+
		"OnActiveSec=1s\nOnUnitInactiveSec=%ds\nAccuracySec=1s\n\n[Install]\nWantedBy=timers.target\n",
		int(job.collect.Seconds()))
	return service, timer, nil
}
