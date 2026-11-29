//go:build live_shadow && unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func shadowConsole(_ *exec.Cmd) {}

func shadowInterrupt(t *testing.T, pid int) {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err == nil {
		err = process.Signal(os.Interrupt)
	}
	if err != nil {
		t.Fatalf("投递 SIGINT：%v", err)
	}
}

func shadowWatchCollector(t *testing.T, pid int) func() bool {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	exited := func() bool {
		err := process.Signal(syscall.Signal(0))
		switch {
		case err == nil:
			return false
		case errors.Is(err, os.ErrProcessDone), errors.Is(err, syscall.ESRCH):
			return true
		default:
			t.Fatalf("检查假采集进程 %d：%v", pid, err)
			return false
		}
	}
	t.Cleanup(func() {
		if !exited() {
			_ = process.Kill()
		}
		_ = process.Release()
	})
	return exited
}
