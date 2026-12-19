// Command fakego stands in for the go command in runtime/code tests. Its
// behaviour comes from files next to the executable, because the engine runs
// the go command with an empty environment:
//
//	mode        "sleep": a build starts a child process and then blocks
//	            "stallprobe": the toolchain probe (go env) blocks
//	            anything else: a build writes a small file to -o and succeeds
//	starts.log  one line per build started
//	child.pid   the pid of the child that a sleeping build started
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(1)
	}
	dir := filepath.Dir(exe)
	args := os.Args[1:]
	if len(args) == 0 {
		os.Exit(2)
	}
	switch args[0] {
	case "env":
		if mode, _ := os.ReadFile(filepath.Join(dir, "mode")); string(mode) == "stallprobe" {
			time.Sleep(time.Hour) // a toolchain that never answers its probe
		}
		fmt.Println("go1.27.0")
		fmt.Println("/fake/goroot")
	case "sleepchild":
		_ = os.WriteFile(filepath.Join(dir, "child.pid"), []byte(strconv.Itoa(os.Getpid())), 0o644)
		time.Sleep(time.Hour)
	case "build":
		f, err := os.OpenFile(filepath.Join(dir, "starts.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintln(f, "start")
			f.Close()
		}
		mode, _ := os.ReadFile(filepath.Join(dir, "mode"))
		switch string(mode) {
		case "killed": // the compiler is killed after it wrote some output
			fmt.Fprintln(os.Stderr, "# node")
			if p, err := os.FindProcess(os.Getpid()); err == nil {
				_ = p.Kill()
			}
			time.Sleep(time.Hour)
		case "oom": // go reports a compiler subprocess the kernel killed
			fmt.Fprintln(os.Stderr, "# node\n/fake/goroot/pkg/tool/compile: signal: killed")
			os.Exit(1)
		}
		if string(mode) == "sleep" {
			child := exec.Command(exe, "sleepchild")
			if err := child.Start(); err != nil {
				os.Exit(1)
			}
			time.Sleep(time.Hour)
			return
		}
		for i, a := range args {
			if a == "-o" && i+1 < len(args) {
				_ = os.WriteFile(args[i+1], []byte("\x00asm\x01\x00\x00\x00"), 0o644)
			}
		}
	}
}
