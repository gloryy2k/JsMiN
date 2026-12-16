//go:build !windows

package sidecar

import (
	"os/exec"
	"syscall"
)

// job is the tool's own process group: its children join it, so a timeout or close kills
// the whole tree, as the Job Object does on Windows.
type job struct{ pgid int }

func newJob() (*job, error) { return &job{}, nil }

func (*job) setup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func (j *job) assign(pid int) error { j.pgid = pid; return nil }

func (j *job) kill() {
	if j.pgid > 0 {
		syscall.Kill(-j.pgid, syscall.SIGKILL)
	}
}

// close mirrors kill-on-close: nothing the tool started outlives Run.
func (j *job) close() { j.kill() }
