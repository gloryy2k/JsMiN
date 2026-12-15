package sidecar

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The test binary doubles as the tool: parent mode starts a grandchild, writes its PID
// and hangs; grandchild mode just hangs.
func TestMain(m *testing.M) {
	switch os.Getenv("SIDECAR_ROLE") {
	case "parent":
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), "SIDECAR_ROLE=child")
		c.Start()
		os.WriteFile(os.Getenv("SIDECAR_PIDFILE"), []byte(strconv.Itoa(c.Process.Pid)), 0o600)
		time.Sleep(time.Minute)
		os.Exit(0)
	case "child":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "exit3":
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func alive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	windows.GetExitCodeProcess(h, &code)
	return code == 259 // STILL_ACTIVE
}

func TestTimeoutKillsWholeTree(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("SIDECAR_ROLE", "parent")
	t.Setenv("SIDECAR_PIDFILE", pidfile)
	start := time.Now()
	res, err := Run(2*time.Second, "", os.Args[0])
	if err != nil || !res.TimedOut {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatal("did not stop at the timeout")
	}
	b, _ := os.ReadFile(pidfile)
	pid, _ := strconv.Atoi(string(b))
	time.Sleep(300 * time.Millisecond)
	if pid == 0 || alive(pid) {
		t.Fatalf("grandchild %d survived the timeout", pid)
	}
}

func TestExitCode(t *testing.T) {
	t.Setenv("SIDECAR_ROLE", "exit3")
	res, err := Run(10*time.Second, "", os.Args[0])
	if err != nil || res.ExitCode != 3 || res.TimedOut {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, err := Run(time.Second, "", "no-such-tool-xyz"); err == nil {
		t.Fatal("missing tool must be an error")
	}
}
