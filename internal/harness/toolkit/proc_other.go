//go:build !unix

package toolkit

import "os/exec"

// configureProcessGroup keeps exec.CommandContext's default behavior of
// killing the direct child process when the context is canceled.
func configureProcessGroup(cmd *exec.Cmd) {}

// killProcessGroupAfterWait is a no-op on platforms without Unix process
// groups; exec.CommandContext still kills the direct child on cancellation.
func killProcessGroupAfterWait(cmd *exec.Cmd) {}
