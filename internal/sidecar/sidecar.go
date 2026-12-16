// Package sidecar runs external tools (jadx) the way CLAUDE.md §3 asks: a timeout, the
// exit code classified, and the whole process tree in a Job Object (Windows) or process
// group (elsewhere) so a timeout kills every child, not just the parent.
package sidecar

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"
)

type Result struct {
	ExitCode int
	TimedOut bool
	Stdout   string // last 4 KB
	Stderr   string // last 4 KB
}

// Run starts name args in dir and waits at most timeout. err is set only when the tool
// could not start at all; a non-zero exit or a timeout is in Result for the caller to classify.
func Run(timeout time.Duration, dir, name string, args ...string) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var out, errb tail
	cmd.Stdout, cmd.Stderr = &out, &errb
	job, err := newJob()
	if err != nil {
		return Result{}, err
	}
	defer job.close() // kill-on-close: nothing outlives us
	job.setup(cmd)
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	if err := job.assign(cmd.Process.Pid); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return Result{}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var res Result
	select {
	case err = <-done:
	case <-ctx.Done():
		res.TimedOut = true
		job.kill()
		cmd.Process.Kill()
		err = <-done
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
	} else if err != nil && !res.TimedOut {
		return res, err
	}
	res.Stdout, res.Stderr = out.String(), errb.String()
	return res, nil
}

type tail struct{ b bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	t.b.Write(p)
	if t.b.Len() > 8<<10 {
		keep := append([]byte(nil), t.b.Bytes()[t.b.Len()-4<<10:]...)
		t.b.Reset()
		t.b.Write(keep)
	}
	return len(p), nil
}

func (t *tail) String() string {
	b := t.b.Bytes()
	return string(b[max(0, len(b)-4<<10):])
}
