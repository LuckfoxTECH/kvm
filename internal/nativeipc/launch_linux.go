//go:build linux

package nativeipc

import "syscall"

// procAttr puts the helper into its own process group and asks the kernel to kill
// it when this process dies. Without Pdeathsig a crash of the parent leaves an
// orphan holding the video, audio or network device until reboot.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
}
