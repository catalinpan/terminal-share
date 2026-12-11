//go:build linux

package sandbox

import "syscall"

// Commands die with the server instead of outliving it.
func setParentDeathSignal(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGKILL }
