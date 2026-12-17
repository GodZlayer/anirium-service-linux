//go:build linux

package main

import (
	"context"
	"os/exec"
)

// mediaCommandContext runs a media tool. POSIX has no equivalent of the Win32
// CREATE_NO_WINDOW flag, so a plain command is enough.
func mediaCommandContext(ctx context.Context, executable string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, executable, args...)
}
