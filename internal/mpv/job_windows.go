//go:build windows

package mpv

import (
	"log"
	"os"

	"github.com/nagare-project/nagare/internal/procutil"
)

// bindToNagare 把刚起来的 mpv 放进共享作业对象（KILL_ON_JOB_CLOSE）：nagare 不管怎么结束，
// 系统都会把里面的 mpv 及其子进程一并结束。失败只记日志，mpv 照常播放。
func bindToNagare(p *os.Process) {
	if err := procutil.BindKillOnExit(p); err != nil {
		log.Printf("mpv: 没能把 mpv 绑到 nagare 上（nagare 被强行结束时 mpv 会留下来）：%v", err)
	}
}
