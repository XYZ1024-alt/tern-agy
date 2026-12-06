//go:build !windows

package main

import (
	"os"
	"syscall"
)

func execNativeAgy(bin string, args []string) error {
	argv := append([]string{bin}, args...)
	return syscall.Exec(bin, argv, os.Environ())
}
