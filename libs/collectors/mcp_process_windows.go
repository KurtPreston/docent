//go:build windows

package collectors

import "os/exec"

// Windows uses CommandContext's direct-child cancellation.
func configureMCPProcess(cmd *exec.Cmd) {}
