-- 进度条：缓冲范围、章节缝、两端的时间、悬停时的时间与缩略图、拖动跳转。
--
-- 缩略图由 thumbfast（scripts/thumbfast.lua，MPL-2.0）生成，它广播 thumbfast-info 告诉我们
-- 尺寸与能不能用（网络流上它是关的）；我们只负责告诉它画在哪、画哪一秒。

local mp = require 'mp'
local utils = require 'mp.utils'
local draw = require 'draw'
local core = require 'core'
local tracks = require 'tracks'

local S, T, MONO = core.S, core.T, core.MONO
local style = core.text_style
local M = {}

local DRAG_SEEK_INTERVAL = 0.08
local HEATMAP_HEIGHT_REST = 12
local HEATMAP_HEIGHT_HOVER = 28
local HEATMAP_PLAYED_OPACITY = 0.30
local HEATMAP_UNPLAYED_OPACITY = 0.15
local HEATMAP_BADGE_SHIFT = 10

local thumbfast = { width = 0, height = 0, disabled = true, available = false }
local thumb_wanted, thumb_shown = false, false

-- 进度条两端与中线的位置
function M.geometry()
	local s = core.scale()
	return T.space.xl * s, S.w - T.space.xl * s, S.h - 112 * s
end

function M.time_at(x)
	if (S.duration or 0) <= 0 then
		return nil
	end
	local x1, x2 = M.geometry()
	local frac = math.max(0, math.min(1, (x - x1) / math.max(1, x2 - x1)))
	return frac * (S.duration or 0)
end

local function heatmap_data()
	local dm = S.danmaku
	if not dm or type(dm.heatmap) ~= "table" or #dm.heatmap == 0 then
		return nil
	end
	if not tracks.danmaku_visible() then
		return nil
	end
	return dm.heatmap
end

-- 磨砂白弹幕热力波浪：贴在进度条顶边上方，按播放头 px 切成已播（略亮）与未播（更柔）两段
local function draw_heatmap(c, hm, x1, x2, base_y, px, hovering)
	local s = core.scale()
	local width = x2 - x1
	if width <= 0 then
		return
	end
	local max_h = (hovering and HEATMAP_HEIGHT_HOVER or HEATMAP_HEIGHT_REST) * s
	local n = #hm
	local pts = {}
	if n == 1 then
		local v = math.max(0, math.min(1, tonumber(hm[1]) or 0))
		local y = base_y - v * max_h
		pts[1] = { x1, y }
		pts[2] = { x2, y }
	else
		for i = 1, n do
			local v = math.max(0, math.min(1, tonumber(hm[i]) or 0))
			pts[i] = { x1 + width * (i - 1) / (n - 1), base_y - v * max_h }
		end
	end

	local split_x = math.max(x1, math.min(x2, px))
	if split_x <= x1 + 0.5 then
		c:wave(pts, base_y, T.color.text, HEATMAP_UNPLAYED_OPACITY)
		return
	end
	if split_x >= x2 - 0.5 then
		c:wave(pts, base_y, T.color.text, HEATMAP_PLAYED_OPACITY)
		return
	end

	local left_pts, right_pts = {}, {}
	local split_done = false
	for i = 1, #pts do
		local p = pts[i]
		if p[1] < split_x then
			left_pts[#left_pts + 1] = p
		elseif not split_done then
			split_done = true
			if math.abs(p[1] - split_x) < 1e-4 then
				left_pts[#left_pts + 1] = p
				right_pts[#right_pts + 1] = p
			else
				local prev = pts[i - 1]
				local dx = p[1] - prev[1]
				local frac = dx > 0 and ((split_x - prev[1]) / dx) or 0
				local split_p = { split_x, prev[2] + (p[2] - prev[2]) * frac }
				left_pts[#left_pts + 1] = split_p
				right_pts[#right_pts + 1] = split_p
				right_pts[#right_pts + 1] = p
			end
		else
			right_pts[#right_pts + 1] = p
		end
	end
	if #left_pts >= 2 then
		c:wave(left_pts, base_y, T.color.text, HEATMAP_PLAYED_OPACITY)
	end
	if #right_pts >= 2 then
		c:wave(right_pts, base_y, T.color.text, HEATMAP_UNPLAYED_OPACITY)
	end
end

-- 悬停：竖线 + 时间 + 缩略图
local function draw_hover(c, px, cy, t, dur, has_heatmap)
	local s = core.scale()
	local x1, x2 = M.geometry()
	local hx = S.drag == "seek" and px or math.max(x1, math.min(x2, S.mx))
	local ht = S.drag == "seek" and t or (M.time_at(hx) or 0)
	if S.drag ~= "seek" then
		c:rect(hx - 1 * s, cy - 9 * s, hx + 1 * s, cy + 9 * s, { color = T.color.text })
	end
	-- 时间提示：压在画面上的小胶囊（徽标遮罩 + 等宽数字），有热力图时往上让出波峰高度
	local shift = has_heatmap and HEATMAP_BADGE_SHIFT * s or 0
	local label = core.fmt_time(ht, dur >= 3600)
	local st = style("caption", { align = 5, color = T.color.text, font = MONO })
	local lw = draw.text_width(label, st.size) + T.space.md * s
	local lx = math.max(lw / 2 + T.space.xs * s, math.min(S.w - lw / 2 - T.space.xs * s, hx))
	c:rect(lx - lw / 2, cy - 44 * s - shift, lx + lw / 2, cy - 20 * s - shift, { color = T.color.badge_scrim, radius = T.radius.full * s })
	c:text(lx, cy - 32 * s - shift, label, st)
	-- 缩略图：时间提示正上方，左右不出窗口
	if thumbfast.available and not thumbfast.disabled and thumbfast.width > 0 then
		local tw, th = thumbfast.width, thumbfast.height
		local margin = T.space.sm * s
		local tx = math.floor(math.min(S.w - tw - margin, math.max(margin, lx - tw / 2)))
		local ty = math.floor(cy - 52 * s - shift - th)
		local b = math.max(1, 2 * s)
		-- 外框：缩略图本身是直角的位图（thumbfast 画的），外框圆角超过边宽的约 3.4 倍，位图的角就会从圆角外露出来
		c:rect(tx - b, ty - b, tx + tw + b, ty + th + b, { color = T.color.text, radius = 2 * b })
		mp.commandv("script-message-to", "thumbfast", "thumb", tostring(ht), tostring(tx), tostring(ty))
		thumb_wanted, thumb_shown = true, true
	end
end

function M.draw(c)
	local s = core.scale()
	local x1, x2, cy = M.geometry()
	local dur = S.duration or 0
	local hovering = S.drag == "seek" or (S.hover_id == "seek")
	local th = (hovering and 8 or 6) * s
	local y1, y2 = cy - th / 2, cy + th / 2
	local width = x2 - x1
	local t = S.drag == "seek" and S.drag_time or S.time
	local frac = dur > 0 and math.max(0, math.min(1, t / dur)) or 0
	local px = x1 + width * frac
	local hm = heatmap_data()
	if hm then
		draw_heatmap(c, hm, x1, x2, y1, px, hovering)
	end
	c:rect(x1, y1, x2, y2, { color = T.color.player_track, radius = th / 2 })
	-- 已经可以直接拖过去的部分：本地文件是整条，网络流按 mpv 的缓存范围
	if dur > 0 then
		if not S.network then
			c:rect(x1, y1, x2, y2, { color = T.color.player_buffered, radius = th / 2 })
		else
			for _, r in ipairs(S.ranges) do
				local a = x1 + width * math.max(0, math.min(1, (r.start or 0) / dur))
				local b = x1 + width * math.max(0, math.min(1, (r["end"] or 0) / dur))
				if b - a > 1 then
					c:rect(a, y1, b, y2, { color = T.color.player_buffered, radius = th / 2 })
				end
			end
		end
	end
	if px - x1 > 0.5 then
		c:rect(x1, y1, px, y2, { color = T.color.accent, radius = th / 2 })
	end
	-- 章节（片头、片尾）在进度条上留一道缝
	if dur > 0 then
		for _, ch in ipairs(S.chapters) do
			local tx = ch.time or 0
			if tx > 0.5 and tx < dur - 0.5 then
				local cx = x1 + width * tx / dur
				c:rect(cx - 1 * s, y1 - 0.5, cx + 1 * s, y2 + 0.5, { color = T.color.bg })
			end
		end
	end
	c:circle(px, cy, 8 * s, { color = T.color.text })
	core.add_element("seek", x1 - 8 * s, cy - 14 * s, x2 + 8 * s, cy + 14 * s, nil)

	if hovering and dur > 0 then
		draw_hover(c, px, cy, t, dur, hm ~= nil)
	end

	-- 两端的时间：等宽数字（每秒都在跳，界面主字体的数字是比例宽的，会左右抖）。等宽字体的数字比同字号的
	-- 中文字体显大，用 caption 一档；播到哪是主文字，总长是次要文字。字底下是画面（亮的画面上遮罩也压不黑），
	-- 带文字描边
	local long = dur >= 3600
	local ty = S.h - 86 * s
	local halo = core.HALO * s
	c:text(x1, ty, core.fmt_time(t, long), style("caption", { align = 4, color = T.color.text, font = MONO, outline = halo }))
	if dur > 0 then
		c:text(x2, ty, core.fmt_time(dur, long), style("caption", { align = 6, color = T.color.text_secondary, font = MONO, outline = halo }))
	end
end

-- 每次重绘开始时调用；重绘结束时 end_frame 看这一帧还要不要缩略图
function M.begin_frame()
	thumb_wanted = false
end

-- 离开进度条（或界面收起）：缩略图要单独清掉，它不在我们的 overlay 里
function M.end_frame()
	if thumb_shown and not thumb_wanted then
		mp.commandv("script-message-to", "thumbfast", "clear")
		thumb_shown = false
	end
end

function M.is_buffered(t)
	if not t then
		return false
	end
	for _, r in ipairs(S.ranges or {}) do
		local a, b = r.start, r["end"]
		if a and b and t >= a and t <= b then
			return true
		end
	end
	return false
end

function M.preview()
	local t = M.time_at(S.mx)
	if t then
		S.drag_time = t
	end
end

-- 拖动中按光标位置跳转：本地文件与网络流已缓存区按关键帧限频预览，网络流未缓存区只更新预览位置、松手时精确跳一次
function M.drag(final)
	local t = M.time_at(S.mx)
	if not t then
		return -- 片长还不知道（直播流、刚打开）：拖了也不知道该跳到哪
	end
	S.drag_time = t
	if final then
		mp.commandv("seek", t, "absolute+exact")
		return
	end
	if S.network and not M.is_buffered(t) then
		return
	end
	local now = mp.get_time()
	if now - S.last_drag_seek > DRAG_SEEK_INTERVAL then
		S.last_drag_seek = now
		mp.commandv("seek", t, "absolute+keyframes")
	end
end

mp.register_script_message("thumbfast-info", function(json)
	local data = utils.parse_json(json or "")
	if type(data) == "table" and data.width and data.height then
		thumbfast = data
		core.request_render()
	end
end)

return M
