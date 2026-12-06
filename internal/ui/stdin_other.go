//go:build !windows

package ui

import "io"

// CustomStdinReader returns nil on Unix platforms where os.Stdin already reads
// 4096-byte chunks via standard file descriptor polling.
func CustomStdinReader() io.ReadCloser {
	return nil
}
