//go:build !linux

package metatesting

import "os/exec"

// endWithParent does nothing where the parent's death signal is not
// Linux's (pdeath_linux.go).
func endWithParent(*exec.Cmd) {}
