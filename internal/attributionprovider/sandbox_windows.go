package attributionprovider

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// As on Unix, the CLI supplies the read-only policy. The job controls
// process lifetime, not access to credentials or the network.
func sandboxedCommand(ctx context.Context, exe, work, model, schema string) (*exec.Cmd, error) {
	if !filepath.IsAbs(exe) || !strings.EqualFold(filepath.Ext(exe), ".exe") {
		return nil, ErrUnavailable
	}
	c := exec.CommandContext(ctx, exe, invocationArgs(work, model, schema)...)
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	return c, nil
}
func killSandboxGroup(c *exec.Cmd) {
	if c.Process != nil && c.Cancel != nil {
		_ = c.Cancel()
	}
}

// Attach our own suspended child before it can spawn any descendants.
func runSandbox(c *exec.Cmd) error {
	job, e := windows.CreateJobObject(nil, nil)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(job)
	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, e = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit))); e != nil {
		return e
	}
	c.Cancel = func() error {
		_ = c.Process.Kill()
		return windows.TerminateJobObject(job, 1)
	}
	if e = c.Start(); e != nil {
		return e
	}
	if e = startInJob(job, uint32(c.Process.Pid)); e != nil {
		_ = c.Process.Kill()
		_ = c.Wait()
		return e
	}
	return c.Wait()
}
func startInJob(job windows.Handle, pid uint32) error {
	p, e := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(p)
	if e = windows.AssignProcessToJobObject(job, p); e != nil {
		return e
	}
	snap, e := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if e != nil {
		return e
	}
	defer windows.CloseHandle(snap)
	var t windows.ThreadEntry32
	t.Size = uint32(unsafe.Sizeof(t))
	for e = windows.Thread32First(snap, &t); e == nil; e = windows.Thread32Next(snap, &t) {
		if t.OwnerProcessID != pid {
			continue
		}
		h, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, t.ThreadID)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(h)
		_, err = windows.ResumeThread(h)
		return err
	}
	return e
}
