//go:build !windows

package sidecar

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// alive treats a zombie as dead: a killed grandchild may wait unreaped under a PID 1 that never reaps.
func alive(pid int) bool {
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		return len(f) > 0 && f[0] != "Z"
	} else if !os.IsNotExist(err) {
		return syscall.Kill(pid, 0) == nil
	}
	return false
}
