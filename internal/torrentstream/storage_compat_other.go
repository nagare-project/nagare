//go:build !unix

package torrentstream

// 非 Unix 平台（Windows / wasm）上游 anacrolix 走 sys-lame.go（普通 SeekStart），不调用 SEEK_DATA。
func isSeekDataUnsupported(error) bool { return false }
