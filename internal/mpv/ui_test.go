package mpv

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrepareUIConfigWritesBundledTree(t *testing.T) {
	dir := t.TempDir()
	got, err := PrepareUIConfig(dir)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(got))
	assert.Equal(t, filepath.Join(dir, uiDirName), got)
	for _, rel := range []string{"mpv.conf", "input.conf", "scripts/nagare/main.lua"} {
		content, err := os.ReadFile(filepath.Join(got, filepath.FromSlash(rel)))
		require.NoError(t, err, rel)
		want, err := uiFiles.ReadFile("ui/" + rel)
		require.NoError(t, err)
		assert.Equal(t, want, content, rel)
	}
}

// 升级 nagare 之后，旧版本留下的脚本必须清掉：mpv 会加载 scripts/ 下的每一个文件。
func TestPrepareUIConfigRemovesStaleFilesOnlyInManagedPaths(t *testing.T) {
	dir := t.TempDir()
	root, err := PrepareUIConfig(dir)
	require.NoError(t, err)

	stale := filepath.Join(root, "scripts", "old-skin.lua")
	require.NoError(t, os.WriteFile(stale, []byte("-- old"), 0o600))
	staleDir := filepath.Join(root, "scripts", "gone", "main.lua")
	require.NoError(t, os.MkdirAll(filepath.Dir(staleDir), 0o700))
	require.NoError(t, os.WriteFile(staleDir, []byte("-- old"), 0o600))
	// mpv 自己往配置目录里写的东西不在我们管的路径下，不能误删
	unmanaged := filepath.Join(root, "watch_later", "ABC")
	require.NoError(t, os.MkdirAll(filepath.Dir(unmanaged), 0o700))
	require.NoError(t, os.WriteFile(unmanaged, []byte("x"), 0o600))

	_, err = PrepareUIConfig(dir)
	require.NoError(t, err)
	assert.NoFileExists(t, stale)
	assert.NoDirExists(t, filepath.Dir(staleDir))
	assert.FileExists(t, unmanaged)
	assert.FileExists(t, filepath.Join(root, "scripts", "nagare", "main.lua"))
}

func TestPrepareUIConfigRepairsModifiedFiles(t *testing.T) {
	dir := t.TempDir()
	root, err := PrepareUIConfig(dir)
	require.NoError(t, err)
	conf := filepath.Join(root, "mpv.conf")
	require.NoError(t, os.WriteFile(conf, []byte("osc=yes\n"), 0o600))

	_, err = PrepareUIConfig(dir)
	require.NoError(t, err)
	want, err := uiFiles.ReadFile("ui/mpv.conf")
	require.NoError(t, err)
	got, err := os.ReadFile(conf)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestBuildArgsUsesConfigDirAndVolume(t *testing.T) {
	volume := 70
	args := buildArgs(LaunchOptions{
		MediaPath:  "/media/a.mkv",
		ConfigDir:  "/cfg/mpv-config",
		ScriptOpts: []string{"thumbfast-mpv_path=/opt/mpv, with comma/mpv"},
		Volume:     &volume,
	}, "/tmp/sock")
	assert.Contains(t, args, "--config-dir=/cfg/mpv-config")
	assert.Contains(t, args, "--volume=70")
	assert.Contains(t, args, "--script-opts-append=thumbfast-mpv_path=/opt/mpv, with comma/mpv", "逐条传，值里的逗号不能被拆开")
	// 媒体路径永远在最后、跟在 "--" 后面
	assert.Equal(t, []string{"--", "/media/a.mkv"}, args[len(args)-2:])

	titled := buildArgs(LaunchOptions{MediaPath: "/media/a.mkv", Title: "葬送的芙莉莲 第 11 集"}, "/tmp/sock")
	assert.Contains(t, titled, "--force-media-title=葬送的芙莉莲 第 11 集", "界面顶栏读 media-title，不强制就显示文件名")

	fallback := buildArgs(LaunchOptions{MediaPath: "/media/a.mkv", NoConfig: true}, "/tmp/sock")
	assert.Contains(t, fallback, "--no-config", "界面配置没准备好时也不能去读用户自己的配置")

	plain := buildArgs(LaunchOptions{MediaPath: "/media/a.mkv"}, "/tmp/sock")
	for _, a := range plain {
		assert.NotContains(t, a, "--config-dir")
		assert.NotContains(t, a, "--no-config")
		assert.NotContains(t, a, "--volume")
	}
}

func TestUIConfigPreparerSerializesCachesSelfHealsAndRetriesOnError(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	var shouldFail atomic.Bool
	shouldFail.Store(true)

	p := NewUIConfigPreparer(dir)
	p.prepare = func(d string) (string, error) {
		calls.Add(1)
		if shouldFail.Load() {
			return "", errors.New("disk busy")
		}
		return PrepareUIConfig(d)
	}

	// 失败不缓存：Warm 失败后下次 Prepare 允许重试
	p.Warm()
	assert.EqualValues(t, 1, calls.Load())

	shouldFail.Store(false)
	var wg sync.WaitGroup
	roots := make([]string, 8)
	errs := make([]error, 8)
	for i := range roots {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			roots[i], errs[i] = p.Prepare()
		}(i)
	}
	wg.Wait()

	for i := range roots {
		require.NoError(t, errs[i])
		assert.Equal(t, filepath.Join(dir, uiDirName), roots[i])
	}
	// 并发 8 次应串行合并成 1 次真实 PrepareUIConfig（总计 1 次失败 + 1 次成功）
	assert.EqualValues(t, 2, calls.Load())

	// 外部删掉 mpv.conf 后，下次 Prepare 探活失败自动重新同步修复
	conf := filepath.Join(roots[0], "mpv.conf")
	require.NoError(t, os.Remove(conf))
	got, err := p.Prepare()
	require.NoError(t, err)
	assert.Equal(t, roots[0], got)
	assert.FileExists(t, conf)
	assert.EqualValues(t, 3, calls.Load())
}

func TestNagareLuaSyntax(t *testing.T) {
	luajit, err := exec.LookPath("luajit")
	if err != nil {
		t.Skip("luajit not found in PATH")
	}
	dir := t.TempDir()
	root, err := PrepareUIConfig(dir)
	require.NoError(t, err)

	scripts, err := filepath.Glob(filepath.Join(root, "scripts", "nagare", "*.lua"))
	require.NoError(t, err)
	require.NotEmpty(t, scripts)

	for _, script := range scripts {
		cmd := exec.Command(luajit, "-bl", script)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "luajit syntax check failed for %s:\n%s", filepath.Base(script), string(out))
	}
}

func TestNagareUISeekbarAndSeekBuffering(t *testing.T) {
	luajit, err := exec.LookPath("luajit")
	if err != nil {
		t.Skip("luajit not found in PATH")
	}
	dir := t.TempDir()
	root, err := PrepareUIConfig(dir)
	require.NoError(t, err)

	scriptDir := filepath.Join(root, "scripts", "nagare")
	harnessPath := filepath.Join(dir, "test_nagare_ui.lua")
	const harness = `
local script_dir = arg[1]
package.path = script_dir .. "/?.lua;" .. package.path

local now = 10.0
local observers = {}
local events = {}
local key_bindings = {}
local timers = {}
local periodic_timers = {}
local commands = {}
local overlay_updates = 0
local last_overlay_data = ""

local function make_timer(due, fn)
	local tm = { due = due, fn = fn, killed = false }
	function tm:kill()
		self.killed = true
	end
	timers[#timers + 1] = tm
	return tm
end

local mp = {}
function mp.get_time() return now end
function mp.get_property(name)
	if name == "platform" then return "darwin" end
	return nil
end
function mp.get_property_bool() return false end
function mp.get_property_number(_, def) return def or 0 end
function mp.set_property() end
function mp.set_property_bool() end
function mp.set_property_number() end
function mp.set_property_native() end
function mp.enable_key_bindings() end
function mp.disable_key_bindings() end
function mp.register_script_message() end
function mp.add_key_binding() end
function mp.commandv(...)
	commands[#commands + 1] = { ... }
end
function mp.create_osd_overlay()
	local o = { res_x = 0, res_y = 0, data = "" }
	function o:update()
		overlay_updates = overlay_updates + 1
		last_overlay_data = self.data or ""
	end
	return o
end
function mp.observe_property(name, _, fn)
	observers[name] = observers[name] or {}
	observers[name][#observers[name] + 1] = fn
end
function mp.register_event(name, fn)
	events[name] = events[name] or {}
	events[name][#events + 1] = fn
end
function mp.set_key_bindings(list, section)
	key_bindings[section] = {}
	for _, entry in ipairs(list) do
		key_bindings[section][entry[1]] = { up = entry[2], down = entry[3] }
	end
end
function mp.add_timeout(sec, fn)
	return make_timer(now + sec, fn)
end
function mp.add_periodic_timer(interval, fn)
	local tm = { interval = interval, next_due = now + interval, fn = fn, killed = false }
	function tm:kill() self.killed = true end
	periodic_timers[#periodic_timers + 1] = tm
	return tm
end

package.preload["mp"] = function() return mp end
package.preload["mp.utils"] = function()
	return {
		parse_json = function() return nil end,
	}
end

local function emit_prop(name, val)
	for _, fn in ipairs(observers[name] or {}) do
		fn(name, val)
	end
end

local function emit_event(name)
	for _, fn in ipairs(events[name] or {}) do
		fn()
	end
end

local function advance(dt)
	local target = now + dt
	while true do
		local next_t, next_kind, next_item = nil, nil, nil
		for _, tm in ipairs(timers) do
			if not tm.killed and tm.due <= target + 1e-9 then
				if not next_t or tm.due < next_t then
					next_t, next_kind, next_item = tm.due, "once", tm
				end
			end
		end
		for _, pt in ipairs(periodic_timers) do
			if not pt.killed and pt.next_due <= target + 1e-9 then
				if not next_t or pt.next_due < next_t then
					next_t, next_kind, next_item = pt.next_due, "periodic", pt
				end
			end
		end
		if not next_t then
			break
		end
		now = next_t
		if next_kind == "once" then
			next_item.killed = true
			next_item.fn()
		else
			next_item.next_due = next_item.next_due + next_item.interval
			next_item.fn()
		end
	end
	now = target
end

local function seek_commands()
	local out = {}
	for _, c in ipairs(commands) do
		if c[1] == "seek" then
			out[#out + 1] = c
		end
	end
	return out
end

local function clear_commands()
	commands = {}
end

local function assert_eq(got, want, msg)
	if got ~= want then
		error(string.format("%s: got %s, want %s", msg, tostring(got), tostring(want)), 2)
	end
end

local function assert_near(got, want, eps, msg)
	if math.abs(got - want) > eps then
		error(string.format("%s: got %s, want %s (±%s)", msg, tostring(got), tostring(want), tostring(eps)), 2)
	end
end

-- 加载真实脚本
dofile(script_dir .. "/main.lua")
local core = require("core")
local seekbar = require("seekbar")
local S = core.S

-- 初始化窗口与片长，渲染出 seekbar 元素
emit_prop("osd-dimensions", { w = 1280, h = 720 })
emit_prop("duration", 1000)
emit_prop("pause", true) -- 保持 UI 可见以便命中 seek 元素
advance(0.05)

local x1, x2, cy = seekbar.geometry()
local function x_for_time(t)
	return x1 + (x2 - x1) * (t / 1000)
end

local mouse_down = key_bindings["nagare-mouse"]["mbtn_left"].down
local mouse_up = key_bindings["nagare-mouse"]["mbtn_left"].up

local function move_to(t)
	emit_prop("mouse-pos", { x = x_for_time(t), y = cy, hover = true })
end

-- 1. is_buffered 边界测试
S.ranges = { { start = 10, ["end"] = 60 }, { start = 120, ["end"] = 180 } }
assert_eq(seekbar.is_buffered(9.9), false, "before range")
assert_eq(seekbar.is_buffered(10), true, "range start boundary")
assert_eq(seekbar.is_buffered(35), true, "inside range")
assert_eq(seekbar.is_buffered(60), true, "range end boundary")
assert_eq(seekbar.is_buffered(90), false, "gap between ranges")
assert_eq(seekbar.is_buffered(150), true, "second range")
assert_eq(seekbar.is_buffered(nil), false, "nil time")

-- 2. 本地文件：保持原行为（按下立即 keyframes，拖动 80ms 限频 keyframes，松开 exact）
emit_prop("demuxer-via-network", false)
clear_commands()
move_to(200)
mouse_down()
local seeks = seek_commands()
assert_eq(#seeks, 1, "local mouse_down emits keyframes seek")
assert_eq(seeks[1][3], "absolute+keyframes", "local mouse_down seek mode")
assert_near(seeks[1][2], 200, 1e-6, "local mouse_down seek target")

advance(0.1)
move_to(400)
seeks = seek_commands()
assert_eq(#seeks, 2, "local drag after 100ms emits keyframes seek")
assert_eq(seeks[2][3], "absolute+keyframes", "local drag seek mode")
assert_near(seeks[2][2], 400, 1e-6, "local drag seek target")

mouse_up()
seeks = seek_commands()
assert_eq(#seeks, 3, "local mouse_up emits exact seek")
assert_eq(seeks[3][3], "absolute+exact", "local mouse_up seek mode")
assert_near(seeks[3][2], 400, 1e-6, "local mouse_up seek target")

-- 3. 网络流单击未缓存位置：按下不发 seek，仅更新预览；松手只发 1 次 exact
emit_prop("demuxer-via-network", true)
emit_prop("demuxer-cache-state", { ["seekable-ranges"] = { { start = 0, ["end"] = 100 } } })
advance(0.1)
clear_commands()

move_to(500)
mouse_down()
assert_eq(S.drag, "seek", "network click enters seek drag")
assert_near(S.drag_time, 500, 1e-6, "network click previews drag_time")
assert_eq(#seek_commands(), 0, "network mouse_down must not emit seek")

mouse_up()
seeks = seek_commands()
assert_eq(#seeks, 1, "network single click emits exactly one seek on release")
assert_eq(seeks[1][3], "absolute+exact", "network single click mode")
assert_near(seeks[1][2], 500, 1e-6, "network single click target")

-- 4. 网络流单击已缓存位置：按下同样不发 seek，松手只发 1 次 exact
advance(0.1)
clear_commands()
move_to(50)
mouse_down()
assert_eq(#seek_commands(), 0, "network buffered mouse_down must not emit seek")
mouse_up()
seeks = seek_commands()
assert_eq(#seeks, 1, "network buffered click emits exactly one seek")
assert_eq(seeks[1][3], "absolute+exact", "network buffered click mode")
assert_near(seeks[1][2], 50, 1e-6, "network buffered click target")

-- 5. 网络流拖动：已缓存区间可限频 keyframes，未缓存区间仅预览不发 seek，松手发 1 次 exact
advance(0.1)
clear_commands()
move_to(20)
mouse_down()
assert_eq(#seek_commands(), 0, "network drag start emits no seek")

advance(0.1)
move_to(80) -- 在 [0, 100] 已缓存区间内
assert_near(S.drag_time, 80, 1e-6, "network drag updates drag_time in buffered range")
seeks = seek_commands()
assert_eq(#seeks, 1, "network drag inside buffered range emits keyframes")
assert_eq(seeks[1][3], "absolute+keyframes", "network buffered drag mode")
assert_near(seeks[1][2], 80, 1e-6, "network buffered drag target")

advance(0.1)
move_to(300) -- 未缓存区间
assert_near(S.drag_time, 300, 1e-6, "network drag updates drag_time in unbuffered range")
assert_eq(#seek_commands(), 1, "network drag in unbuffered range must not emit seek")

advance(0.1)
move_to(700) -- 继续在未缓存区间拖动
assert_near(S.drag_time, 700, 1e-6, "network drag continues updating drag_time")
assert_eq(#seek_commands(), 1, "network drag across unbuffered range emits no extra seeks")

mouse_up()
seeks = seek_commands()
assert_eq(#seeks, 2, "network drag release emits final exact seek")
assert_eq(seeks[2][3], "absolute+exact", "network drag release mode")
assert_near(seeks[2][2], 700, 1e-6, "network drag release target")

-- 6. 网络流无 mousedown 的 tap 回落路径：只发 1 次 exact
advance(0.1)
clear_commands()
move_to(600)
mouse_up()
seeks = seek_commands()
assert_eq(#seeks, 1, "tap without mousedown emits one exact seek")
assert_eq(seeks[1][3], "absolute+exact", "tap without mousedown mode")
assert_near(seeks[1][2], 600, 1e-6, "tap without mousedown target")

-- 7. 网络流 seek 缓冲提示：短于 0.2s 的瞬间 seek 不闪缓冲圈
emit_prop("mouse-pos", { x = 10, y = 10, hover = false })
emit_prop("pause", false)
emit_prop("paused-for-cache", false)
advance(2.5) -- 让 UI 收起
assert_eq(S.shown, false, "UI hidden during playback")
assert_eq(last_overlay_data:find("正在缓冲", 1, true), nil, "no spinner initially")

local t_before = now
emit_prop("seeking", true)
assert_eq(S.seeking, true, "S.seeking tracks property")
assert_eq(S.seek_buffering, false, "no immediate seek_buffering before debounce")
assert(S.flash_until > t_before, "non-drag seek still flashes UI")

advance(0.1)
assert_eq(S.seek_buffering, false, "still no seek_buffering at 0.1s")
emit_prop("seeking", false)
advance(0.3)
assert_eq(S.seek_buffering, false, "cancelled debounce timer must not fire after seeking=false")
assert_eq(last_overlay_data:find("正在缓冲", 1, true), nil, "no spinner after fast seek")

-- 8. 网络流慢 seek（超过 0.2s）：显示缓冲圈、推动旋转、cache-speed 触发重绘，结束后消失
emit_prop("seeking", true)
advance(0.25)
assert_eq(S.seek_buffering, true, "seek_buffering turns true after debounce")
assert(last_overlay_data:find("正在缓冲", 1, true) ~= nil, "overlay shows buffering spinner during slow network seek")

local spin_before = S.spin
advance(0.12)
assert(S.spin > spin_before, "periodic timer advances spin while seek_buffering")

-- 即使控制条隐藏，seek_buffering 时 cache-speed 更新也要重绘
advance(2.5)
assert_eq(S.shown, false, "controls hidden while still seek_buffering")
local updates_before = overlay_updates
emit_prop("cache-speed", 2 * 1024 * 1024)
advance(0.04)
assert(overlay_updates > updates_before, "cache-speed updates trigger redraw while seek_buffering")
assert(last_overlay_data:find("2.0 MB/s", 1, true) ~= nil, "overlay displays cache speed while seek_buffering")

emit_prop("seeking", false)
advance(0.05)
assert_eq(S.seek_buffering, false, "seek_buffering clears when seeking ends")
assert_eq(last_overlay_data:find("正在缓冲", 1, true), nil, "spinner disappears when seeking ends")

-- 9. demuxer-via-network 变为 false 时清除 seek_buffering 与待触发定时器
emit_prop("seeking", true)
advance(0.25)
assert_eq(S.seek_buffering, true, "seek_buffering active before switching to local")
emit_prop("demuxer-via-network", false)
advance(0.05)
assert_eq(S.seek_buffering, false, "seek_buffering cleared when network becomes false")
assert_eq(last_overlay_data:find("正在缓冲", 1, true), nil, "spinner cleared when network becomes false")

-- 本地文件长 seek 不显示 seek_buffering
emit_prop("seeking", false)
emit_prop("seeking", true)
advance(0.5)
assert_eq(S.seek_buffering, false, "local seek must not enable seek_buffering")
emit_prop("seeking", false)

-- 10. start-file 切集时清理待触发定时器与已激活的 seek_buffering
emit_prop("demuxer-via-network", true)
emit_prop("seeking", true)
advance(0.1) -- 定时器仍在等待
emit_event("start-file")
advance(0.3)
assert_eq(S.seeking, false, "start-file resets S.seeking")
assert_eq(S.seek_buffering, false, "start-file kills pending seek buffer timer")

emit_prop("seeking", true)
advance(0.25)
assert_eq(S.seek_buffering, true, "seek_buffering active before start-file")
emit_event("start-file")
advance(0.05)
assert_eq(S.seek_buffering, false, "start-file clears active seek_buffering")
assert_eq(last_overlay_data:find("正在缓冲", 1, true), nil, "spinner cleared after start-file")

-- 11. end-file 时也清理 seek_buffering
emit_prop("seeking", true)
advance(0.25)
assert_eq(S.seek_buffering, true, "seek_buffering active before end-file")
emit_event("end-file")
advance(0.05)
assert_eq(S.seeking, false, "end-file resets S.seeking")
assert_eq(S.seek_buffering, false, "end-file clears seek_buffering")

-- 12. paused-for-cache 与 seek_buffering 叠加时互不误清
emit_prop("paused-for-cache", true)
emit_prop("seeking", true)
advance(0.25)
assert_eq(S.buffering, true, "paused-for-cache active")
assert_eq(S.seek_buffering, true, "seek_buffering active")
emit_prop("seeking", false)
advance(0.05)
assert_eq(S.seek_buffering, false, "seek_buffering cleared")
assert(last_overlay_data:find("正在缓冲", 1, true) ~= nil, "spinner stays visible while paused-for-cache is true")
emit_prop("paused-for-cache", false)
advance(0.05)
assert_eq(last_overlay_data:find("正在缓冲", 1, true), nil, "spinner hides once both clear")
`
	require.NoError(t, os.WriteFile(harnessPath, []byte(harness), 0o600))

	cmd := exec.Command(luajit, harnessPath, scriptDir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "nagare Lua UI behavior test failed:\n%s", string(out))
}

func TestNagareUITracksSelectRestoresSubVisibility(t *testing.T) {
	luajit, err := exec.LookPath("luajit")
	if err != nil {
		t.Skip("luajit not found in PATH")
	}
	dir := t.TempDir()
	root, err := PrepareUIConfig(dir)
	require.NoError(t, err)

	scriptDir := filepath.Join(root, "scripts", "nagare")
	harnessPath := filepath.Join(dir, "test_nagare_tracks.lua")
	const harness = `
local script_dir = arg[1]
package.path = script_dir .. "/?.lua;" .. package.path

local calls = {}
local mp = {}
function mp.get_time() return 0 end
function mp.get_property() return nil end
function mp.get_property_bool() return false end
function mp.get_property_number(_, def) return def or 0 end
function mp.set_property(name, val)
	calls[#calls + 1] = { fn = "set_property", name = name, val = val }
end
function mp.set_property_bool(name, val)
	calls[#calls + 1] = { fn = "set_property_bool", name = name, val = val }
end
function mp.set_property_number(name, val)
	calls[#calls + 1] = { fn = "set_property_number", name = name, val = val }
end
function mp.set_property_native() end
function mp.enable_key_bindings() end
function mp.disable_key_bindings() end
function mp.register_script_message() end
function mp.add_key_binding() end
function mp.set_key_bindings() end
function mp.observe_property() end
function mp.register_event() end
function mp.commandv() end
function mp.add_timeout(_, fn)
	return { kill = function() end, fn = fn }
end
function mp.add_periodic_timer()
	return { kill = function() end }
end
function mp.create_osd_overlay()
	return { res_x = 0, res_y = 0, data = "", update = function() end }
end

package.preload["mp"] = function() return mp end
package.preload["mp.utils"] = function()
	return { parse_json = function() return nil end }
end

local function assert_eq(got, want, msg)
	if got ~= want then
		error(string.format("%s: got %s, want %s", msg, tostring(got), tostring(want)), 2)
	end
end

local core = require("core")
local tracks = require("tracks")
local S = core.S

S.tracks = {
	{ id = 1, type = "sub", lang = "chs", title = "简日双语", external = false },
	{ id = 2, type = "sub", lang = "cht", title = "繁日双语", external = true },
	{ id = 3, type = "sub", title = "nagare-danmaku", external = true },
}
S.sid = false
S.sub_visible = false

local items = tracks.subtitle_items()
-- 关闭字幕 + 2 条对白字幕（弹幕轨不出现）
assert_eq(#items, 3, "subtitle menu count")
assert_eq(items[1].label, "关闭字幕", "first item is off")
assert_eq(items[1].checked, true, "off item checked when sid is false")

-- 选中第 1 条对白字幕：必须同时设 sid=1 与 sub-visibility=true
calls = {}
items[2].action()
assert_eq(#calls, 2, "selecting subtitle emits two property sets")
assert_eq(calls[1].fn, "set_property_number", "first call uses set_property_number")
assert_eq(calls[1].name, "sid", "first call sets sid")
assert_eq(calls[1].val, 1, "first call selects track 1")
assert_eq(calls[2].fn, "set_property_bool", "second call uses set_property_bool")
assert_eq(calls[2].name, "sub-visibility", "second call sets sub-visibility")
assert_eq(calls[2].val, true, "second call restores sub-visibility to true")

-- 选中第 2 条外挂对白字幕同样设 sid=2 与 sub-visibility=true
calls = {}
items[3].action()
assert_eq(#calls, 2, "selecting second subtitle emits two property sets")
assert_eq(calls[1].name, "sid", "sets sid for track 2")
assert_eq(calls[1].val, 2, "selects track 2")
assert_eq(calls[2].name, "sub-visibility", "restores sub-visibility for track 2")
assert_eq(calls[2].val, true, "sub-visibility is true for track 2")

-- 关闭字幕：当主轨不是弹幕时只设 sid="no"
S.sid = 2
items = tracks.subtitle_items()
calls = {}
items[1].action()
assert_eq(#calls, 1, "disabling subtitle emits one call")
assert_eq(calls[1].fn, "set_property", "disabling uses set_property")
assert_eq(calls[1].name, "sid", "disabling sets sid")
assert_eq(calls[1].val, "no", "disabling sets sid=no")
`
	require.NoError(t, os.WriteFile(harnessPath, []byte(harness), 0o600))

	cmd := exec.Command(luajit, harnessPath, scriptDir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "nagare Lua tracks test failed:\n%s", string(out))
}
