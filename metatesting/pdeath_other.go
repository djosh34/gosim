//go:build !linux

package metatesting

import "os/exec"

// startChild starts the test binary cmd. Elsewhere than on Linux, nothing
// kills it when its parent dies (pdeath_linux.go).
func startChild(cmd *exec.Cmd, _ <-chan struct{}) error { return cmd.Start() }
