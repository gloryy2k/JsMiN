package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod/lib/launcher"

	"jsmin/internal/ingest"
	"jsmin/internal/sidecar"
	"jsmin/internal/store"
)

type check struct {
	Name      string `json:"name"`
	OK        bool   `json:"ok"`
	Detail    string `json:"detail"`
	NeededFor string `json:"needed_for"`
}

// doctor checks what each command needs on this machine. It never touches the network.
func doctor(chrome, jadx string) []check {
	var cs []check
	add := func(name string, ok bool, detail, needed string) {
		cs = append(cs, check{name, ok, detail, needed})
	}

	home := store.Home()
	err := os.MkdirAll(home, 0o700)
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(home, "doctor-"); err == nil {
			f.Close()
			os.Remove(f.Name())
		}
	}
	projects, _ := filepath.Glob(filepath.Join(home, "projects", "*", "jsmin.db"))
	add("store", err == nil, home+" ("+strconv.Itoa(len(projects))+" project(s))"+errText(err), "every command")

	gcc, err := exec.LookPath("gcc")
	add("gcc", err == nil, gcc+errText(err)+" — only to build jsmin (CGO for jsluice); MSYS2 ucrt64", "go build")

	if chrome == "" {
		chrome, _ = launcher.LookPath()
	}
	_, err = os.Stat(chrome)
	add("chrome", chrome != "" && err == nil, chrome+" — pass --chrome if elsewhere", "record")

	jv, err := sidecar.Run(time.Minute, "", "java", "-version")
	add("java", err == nil && jv.ExitCode == 0, firstLine(jv.Stderr+jv.Stdout)+errText(err), "import .apk")

	jar, err := ingest.FindJadx(jadx)
	if err != nil {
		add("jadx", false, err.Error(), "import .apk")
	} else {
		v, verr := sidecar.Run(time.Minute, "", "java", "-cp", jar, "jadx.cli.JadxCLI", "--version")
		ver := strings.TrimSpace(v.Stdout)
		if lines := strings.Split(ver, "\n"); len(lines) > 0 {
			ver = strings.TrimSpace(lines[len(lines)-1])
		}
		ok := verr == nil && strings.HasPrefix(ver, ingest.JadxPin)
		add("jadx", ok, jar+" version "+ver+" (tested: "+ingest.JadxPin+"x)"+errText(verr), "import .apk")
	}
	return cs
}

func errText(err error) string {
	if err != nil {
		return " [" + err.Error() + "]"
	}
	return ""
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l)
}
