//go:build live_shadow

package main

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
)

func shadowConsole(cmd *exec.Cmd) {
	const createNewConsole = 0x10
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewConsole, HideWindow: true}
}

func shadowInterrupt(t *testing.T, pid int) {
	t.Helper()
	ctx, cancel := shadowCallContext(t)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLiveShadowCtrlCHelper$")
	cmd.Env = append(shadowEnvironment(), "FISH_SHADOW_CTRL_C_PID="+strconv.Itoa(pid))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("投递 Ctrl+C：%v\n%s", err, out)
	}
}

// Ctrl+C 广播给独立控制台。辅助进程加入该控制台，测试进程留在原控制台。
func TestLiveShadowCtrlCHelper(t *testing.T) {
	value := os.Getenv("FISH_SHADOW_CTRL_C_PID")
	if value == "" {
		t.Skip("由整机验收启动")
	}
	pid, err := strconv.ParseUint(value, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	kernel := syscall.NewLazyDLL("kernel32.dll")
	free := kernel.NewProc("FreeConsole")
	free.Call()
	if ok, _, err := kernel.NewProc("AttachConsole").Call(uintptr(pid)); ok == 0 {
		t.Fatalf("加入 fishd 控制台：%v", err)
	}
	defer free.Call()
	if ok, _, err := kernel.NewProc("SetConsoleCtrlHandler").Call(0, 1); ok == 0 {
		t.Fatalf("忽略辅助进程的 Ctrl+C：%v", err)
	}
	const ctrlCEvent = 0
	if ok, _, err := kernel.NewProc("GenerateConsoleCtrlEvent").Call(ctrlCEvent, 0); ok == 0 {
		t.Fatalf("发送 CTRL_C_EVENT：%v", err)
	}
}

func shadowWatchCollector(t *testing.T, pid int) func() bool {
	t.Helper()
	handle, err := syscall.OpenProcess(syscall.SYNCHRONIZE|syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatalf("打开假采集进程 %d：%v", pid, err)
	}
	t.Cleanup(func() {
		defer syscall.CloseHandle(handle)
		if status, _ := syscall.WaitForSingleObject(handle, 0); status == syscall.WAIT_TIMEOUT {
			if err := syscall.TerminateProcess(handle, 1); err != nil {
				t.Errorf("回收残留假采集进程 %d：%v", pid, err)
				return
			}
			syscall.WaitForSingleObject(handle, 2000)
		}
	})
	return func() bool {
		status, err := syscall.WaitForSingleObject(handle, 0)
		if err != nil {
			t.Fatalf("检查假采集进程 %d：%v", pid, err)
		}
		return status == syscall.WAIT_OBJECT_0
	}
}
