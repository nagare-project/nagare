//go:build !darwin || ios

package api

import "context"

// nativePickDir 在非 macOS 平台上返回 supported: false，由前端回退到内嵌目录浏览。
func nativePickDir(context.Context, string, string) (PickDirResult, error) {
	return PickDirResult{Supported: false, Cancelled: false}, nil
}
