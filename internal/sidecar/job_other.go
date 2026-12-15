//go:build !windows

package sidecar

// shortcut: outside Windows only the parent is killed on timeout; the tool is Windows-first.
type job struct{}

func newJob() (*job, error)   { return &job{}, nil }
func (*job) assign(int) error { return nil }
func (*job) kill()            {}
func (*job) close()           {}
