package mpv

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// 播放器界面：nagare 自己的 mpv 配置目录（mpv.conf、input.conf、Lua 写的控制条与右键菜单），
// 随二进制分发。
//
// nagare 一律用这个目录启动 mpv（--config-dir），不读用户自己的 mpv 配置（2026-10-22 用户定）。
// 这也顺带消掉了两处冲突：用户配置里常见的 autocreate-playlist 会让 mpv 自己接着播同目录的下一集，
// 而 nagare 的会话仍以为在播第一集（进度写错、弹幕错配）；save-position-on-quit 记的续播位置会和
// nagare 传的 --start 打架。

//go:embed all:ui
var uiFiles embed.FS

// uiDirName 是运行时目录下放界面配置的子目录名。
const uiDirName = "mpv-config"

// PrepareUIConfig 把内置界面配置同步到 dir/mpv-config，返回它的绝对路径（交给 --config-dir）。
//
// 每次起播都会调：内容没变的不重写；被改过的改回去；旧版本留下、这一版已经没有的文件删掉 ——
// mpv 会加载 scripts/ 下的每一个文件，留着旧脚本就是两套界面叠在一起。只清理内置配置自己占的
// 那几个顶层路径，mpv 往配置目录里写的其他东西（比如 watch_later/）不碰。
func PrepareUIConfig(dir string) (string, error) {
	root, err := filepath.Abs(filepath.Join(dir, uiDirName))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("创建播放器界面目录: %w", err)
	}
	want := map[string]bool{}
	managed := map[string]bool{} // 内置配置占用的顶层名字
	err = fs.WalkDir(uiFiles, "ui", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(p, "ui"), "/")
		if rel == "" {
			return nil
		}
		managed[strings.SplitN(rel, "/", 2)[0]] = true
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(root, filepath.FromSlash(rel)), 0o700)
		}
		want[rel] = true
		content, err := uiFiles.ReadFile(p)
		if err != nil {
			return err
		}
		return writeIfChanged(filepath.Join(root, filepath.FromSlash(rel)), content)
	})
	if err != nil {
		return "", fmt.Errorf("写出播放器界面: %w", err)
	}
	// 清理失败不算失败：新文件都已经写好了，多出来的旧文件最坏只是多加载一个脚本，
	// 比因此整个退回别的配置好
	if err := removeStale(root, want, managed); err != nil {
		log.Printf("mpv: 清理旧的播放器界面文件失败（不影响播放）：%v", err)
	}
	return root, nil
}

// UIConfigPreparer 在进程生命周期内串行化并缓存 PrepareUIConfig 的结果：
// 后台预热与首次起播并发时在锁内合并同步；成功后缓存路径，后续调用通过 os.Stat(mpv.conf)
// 快速探活，若配置目录被外部删除则自动重新同步；失败不缓存以允许下次重试。
type UIConfigPreparer struct {
	dir     string
	prepare func(string) (string, error)

	mu   sync.Mutex
	root string
}

// NewUIConfigPreparer 构造绑定到 runtimeDir 的播放器界面配置准备器。
func NewUIConfigPreparer(dir string) *UIConfigPreparer {
	return &UIConfigPreparer{dir: dir, prepare: PrepareUIConfig}
}

// Prepare 返回就绪的 mpv 配置目录绝对路径。
func (p *UIConfigPreparer) Prepare() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.root != "" {
		if st, err := os.Stat(filepath.Join(p.root, "mpv.conf")); err == nil && !st.IsDir() {
			return p.root, nil
		}
		p.root = ""
	}
	fn := p.prepare
	if fn == nil {
		fn = PrepareUIConfig
	}
	root, err := fn(p.dir)
	if err != nil {
		return "", err
	}
	p.root = root
	return root, nil
}

// Warm 预热播放器界面配置目录；失败仅记日志，起播时会重试。
func (p *UIConfigPreparer) Warm() {
	if _, err := p.Prepare(); err != nil {
		log.Printf("mpv: 后台预热播放器界面配置失败（起播时重试）：%v", err)
	}
}

// writeIfChanged 只在内容不同时写：先写同目录唯一临时文件再改名，避免并发撞锁与半截脚本。
func writeIfChanged(target string, content []byte) error {
	if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, content) {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".nagare-ui-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// removeStale 删掉 managed 顶层路径之下、不在 want 里的文件，再删掉因此变空的目录。
func removeStale(root string, want, managed map[string]bool) error {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relOS, err := filepath.Rel(root, p)
		if err != nil || relOS == "." {
			return err
		}
		rel := filepath.ToSlash(relOS)
		if !managed[strings.SplitN(rel, "/", 2)[0]] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if !want[rel] {
			return os.Remove(p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 由深到浅删空目录；非空的 Remove 会失败，忽略即可
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if rel, _ := filepath.Rel(root, d); embedHasDir(filepath.ToSlash(rel)) {
			continue
		}
		_ = os.Remove(d)
	}
	return nil
}

// embedHasDir 报告内置配置里有没有这个目录（有的话即使空了也保留）。
func embedHasDir(rel string) bool {
	info, err := fs.Stat(uiFiles, path.Join("ui", rel))
	return err == nil && info.IsDir()
}
