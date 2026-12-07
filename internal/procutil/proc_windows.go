//go:build windows

package procutil

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// createNoWindow 对应 Win32 CREATE_NO_WINDOW：主进程以 -H windowsgui 运行、
// 没有控制台时，避免子进程弹出控制台黑窗。
const createNoWindow uint32 = 0x08000000

// HideConsole 配置子进程在 Windows 上不弹出控制台窗口，并保留已有的 SysProcAttr 字段。
func HideConsole(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}

// 共享作业对象启用 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE：主进程无论正常退出还是被强杀，
// 作业对象的最后一个句柄随进程关闭，系统自动终止绑定的所有子进程（含其派生的孙进程）。
// 作业句柄整个进程只建一次、不主动关闭。
var (
	jobOnce sync.Once
	job     windows.Handle
	jobErr  error
)

func killOnExitJob() (windows.Handle, error) {
	jobOnce.Do(func() {
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			jobErr = fmt.Errorf("建不了作业对象：%w", err)
			return
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			windows.CloseHandle(h)
			jobErr = fmt.Errorf("作业对象设不上 KILL_ON_JOB_CLOSE：%w", err)
			return
		}
		job = h
	})
	return job, jobErr
}

// BindKillOnExit 将子进程加入共享的 KILL_ON_JOB_CLOSE 作业对象。p 为 nil 时为空操作。
func BindKillOnExit(p *os.Process) error {
	if p == nil {
		return nil
	}
	return assignToJob(p.Pid)
}

func assignToJob(pid int) error {
	j, err := killOnExitJob()
	if err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("打不开子进程：%w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(j, h); err != nil {
		return fmt.Errorf("放不进作业对象：%w", err)
	}
	return nil
}
