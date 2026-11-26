//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
)

func isWindows() bool        { return false }
func hideWindow(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killTree(c *exec.Cmd) {
	if c.Process != nil {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL) // cała grupa procesów
	}
}

func readClipboard() string {
	var c *exec.Cmd
	switch {
	case runtime.GOOS == "darwin":
		c = exec.Command("pbpaste")
	case findTool("wl-paste") != "":
		c = exec.Command("wl-paste", "-n")
	case findTool("xclip") != "":
		c = exec.Command("xclip", "-selection", "clipboard", "-o")
	default:
		return ""
	}
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}

func openWindow(url string) {
	if runtime.GOOS == "darwin" {
		for _, b := range []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		} {
			if fileExists(b) {
				c := exec.Command(b, "--app="+url, "--user-data-dir="+appDir+"/browser-profile",
					"--window-size=1100,780", "--no-first-run", "--no-default-browser-check")
				if c.Start() == nil {
					return
				}
			}
		}
		_ = exec.Command("open", url).Start() // Safari itp. – zwykła karta
		return
	}
	fmt.Println("OPEN", url) // Linux: tylko do testów
	_ = exec.Command("xdg-open", url).Start()
}

func pickFolder() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.Command("osascript", "-e",
		`POSIX path of (choose folder with prompt "Wybierz folder zapisu")`).Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(string(out)), "/")
}

func openFolder(dir string) {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", dir).Start()
	}
}
