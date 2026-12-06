//go:build darwin && !ios

package api

import (
	"bytes"
	"context"
	"os/exec"
)

// darwinPickDirScript 通过 on run argv 接收提示语与初始目录，避免任何字符串拼接注入。
const darwinPickDirScript = `on run argv
	set promptText to item 1 of argv
	set initDir to item 2 of argv
	activate
	if initDir is not "" then
		set chosen to choose folder with prompt promptText default location (POSIX file initDir)
	else
		set chosen to choose folder with prompt promptText
	end if
	return POSIX path of chosen
end run`

func nativePickDir(ctx context.Context, prompt, initialDir string) (PickDirResult, error) {
	cmd := exec.CommandContext(ctx, "osascript", "-e", darwinPickDirScript, "--", prompt, initialDir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return PickDirResult{}, ctx.Err()
	}
	return parseDarwinPickDirResult(stdout.String(), stderr.String(), err)
}
