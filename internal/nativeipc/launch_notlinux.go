//go:build !linux

package nativeipc

import "syscall"

// procAttr returns nil: this platform has no death signal, so a helper is only
// stopped through the app context. The kvm helpers need Linux devices anyway, so
// this only matters for a host build that launches nothing real.
func procAttr() *syscall.SysProcAttr { return nil }
