package sidecar

import (
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

type job struct{ h windows.Handle }

func newJob() (*job, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return &job{h}, nil
}

// assign puts the process in the job; children it starts afterwards join it too.
// shortcut: a child started before assign would escape; we run java directly (no early
// children), switch to CREATE_SUSPENDED + resume if a wrapper script is ever needed.
func (j *job) assign(pid int) error {
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(p)
	return windows.AssignProcessToJobObject(j.h, p)
}

func (*job) setup(*exec.Cmd) {}

func (j *job) kill()  { windows.TerminateJobObject(j.h, 1) }
func (j *job) close() { windows.CloseHandle(j.h) }
