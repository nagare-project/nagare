//go:build !darwin || !cgo || ios

package tray

import "context"

func setPickDirLoopRunning(bool) {}

// PickDir 在非 macOS cgo 环境不提供进程内 NSOpenPanel，返回 ok=false 交给调用方回退。
func PickDir(context.Context, string, string) (path string, cancelled bool, ok bool, err error) {
	return "", false, false, nil
}
