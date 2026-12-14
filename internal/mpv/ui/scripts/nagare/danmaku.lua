-- 弹幕极简浮层（方案 1）：单卡三视图（调节 / 选集 / 搜索）。
--
-- 与 Go（internal/player/ui.go）的约定：
--   Go → 界面：state.danmaku（当前集、条数、4 项样式、热力图、缓存剧集、搜索状态与结果）
--             script-message-to nagare danmaku-view <tune|source|search>
--   界面 → Go：danmaku-style <opacity> <area> <fontSize> <scrollDur>
--             danmaku-reset
--             danmaku-source <episodeId>
--             danmaku-load-all
--             danmaku-search <keyword>（仅回车提交）
--             danmaku-search-prompt（宿主支持原生输入弹窗时触发）
--             danmaku-pick-anime <dandanAnimeId> <bgmId> <title>

local mp = require 'mp'
local draw = require 'draw'
local core = require 'core'
local seekbar = require 'seekbar'

local S, T, FONT, MONO = core.S, core.T, core.FONT, core.MONO
local style = core.text_style
local M = {}

local CARD_W = 300
local PAD = 16
local HEADER_H = 30
local HEADER_GAP = 10
local SLIDER_H = 34
local SLIDER_GAP = 8
local SLIDER_R = 9
local FOOTER_GAP = 10
local FOOTER_H = 22
local ROW_H = 35
local MAX_ROWS = 6
local INPUT_H = 36
local DEBOUNCE_SEC = 0.15
local POPOVER_ABOVE_SEEK = 38

local DEFAULTS = {
	opacity = 75,
	area = 0.75,
	fontSize = 50,
	scrollDur = 11,
}

local AREA_STOPS = {
	{ label = "1/4屏", val = 0.25 },
	{ label = "半屏", val = 0.50 },
	{ label = "3/4屏", val = 0.75 },
	{ label = "满屏", val = 0.95 },
}

local SPEED_STOPS = {
	{ label = "极慢", val = 18 },
	{ label = "较慢", val = 14 },
	{ label = "适中", val = 11 },
	{ label = "较快", val = 8 },
	{ label = "极快", val = 5.5 },
}

local SLIDERS = {
	{ key = "opacity", id = "dm_slider_opacity", label = "不透明度", min = 10, max = 100, suffix = "%" },
	{ key = "area", id = "dm_slider_area", label = "显示区域", stops = AREA_STOPS },
	{ key = "fontSize", id = "dm_slider_fontSize", label = "弹幕字号", min = 10, max = 100, step = 10 },
	{ key = "scrollDur", id = "dm_slider_scrollDur", label = "滚动速度", stops = SPEED_STOPS },
}

local SLIDER_BY_ID = {}
for _, sl in ipairs(SLIDERS) do
	SLIDER_BY_ID[sl.id] = sl
end

local open = false
local view = "tune"
local vals = {
	opacity = DEFAULTS.opacity,
	area = DEFAULTS.area,
	fontSize = DEFAULTS.fontSize,
	scrollDur = DEFAULTS.scrollDur,
}
local scroll_source = 0
local scroll_search = 0
local search_text = ""
local last_synced_query = ""
local text_input_active = false

local dragging = nil -- 正在拖动的滑块配置（SLIDERS 项）
local style_timer = nil
local style_dirty = false
local card_rect = nil
local slider_rects = {}
local on_open_cb = nil

------------------------------------------------------------------------
-- 工具函数

local function clamp(v, lo, hi)
	return math.max(lo, math.min(hi, v))
end

local function trim(s)
	return (tostring(s or ""):gsub("^%s+", ""):gsub("%s+$", ""))
end

local function fmt_count(n)
	local s = tostring(math.max(0, math.floor(tonumber(n) or 0)))
	local left, num, right = s:match("^([^%d]*%d)(%d*)(.-)$")
	if not left then
		return s
	end
	return left .. (num:reverse():gsub("(%d%d%d)", "%1,"):reverse()) .. right
end

local function one_line(text, size, max_w)
	if max_w <= 0 then
		return ""
	end
	return draw.wrap(tostring(text or ""), size, max_w, 1)[1] or ""
end

local function nearest_stop_index(stops, v)
	local best_i, best_d = 1, math.huge
	for i, st in ipairs(stops) do
		local d = math.abs((tonumber(v) or 0) - st.val)
		if d < best_d then
			best_i, best_d = i, d
		end
	end
	return best_i
end

local function slider_fill_frac(sl)
	if sl.stops then
		local idx = nearest_stop_index(sl.stops, vals[sl.key])
		return idx / #sl.stops
	end
	return clamp((vals[sl.key] - sl.min) / math.max(1, sl.max - sl.min), 0, 1)
end

local function slider_value_text(sl)
	if sl.stops then
		local idx = nearest_stop_index(sl.stops, vals[sl.key])
		return sl.stops[idx].label, false
	end
	local n = math.floor((vals[sl.key] or DEFAULTS[sl.key] or sl.min) + 0.5)
	return tostring(n) .. (sl.suffix or ""), true
end

local function dm_state()
	return type(S.danmaku) == "table" and S.danmaku or {}
end

------------------------------------------------------------------------
-- 样式防抖与发送

local function cancel_style_timer()
	if style_timer then
		style_timer:kill()
		style_timer = nil
	end
end

local function send_style_now()
	cancel_style_timer()
	style_dirty = false
	core.send(
		"danmaku-style",
		tostring(math.floor(vals.opacity + 0.5)),
		string.format("%.2f", vals.area),
		tostring(math.floor(vals.fontSize + 0.5)),
		string.format("%.1f", vals.scrollDur)
	)
end

local function schedule_style_send()
	style_dirty = true
	cancel_style_timer()
	style_timer = mp.add_timeout(DEBOUNCE_SEC, function()
		style_timer = nil
		if style_dirty then
			send_style_now()
		end
	end)
end

local function apply_slider_x(sl, mx)
	local rect = slider_rects[sl.id]
	if not rect then
		return false
	end
	local t = clamp((mx - rect.x1) / math.max(1, rect.x2 - rect.x1), 0, 1)
	local next_val
	if sl.stops then
		local idx = clamp(math.floor(t * (#sl.stops - 1) + 0.5) + 1, 1, #sl.stops)
		next_val = sl.stops[idx].val
	elseif sl.step then
		local steps = math.floor((sl.max - sl.min) / sl.step + 0.5)
		local idx = clamp(math.floor(t * steps + 0.5), 0, steps)
		next_val = clamp(sl.min + idx * sl.step, sl.min, sl.max)
	else
		next_val = math.floor(sl.min + t * (sl.max - sl.min) + 0.5)
	end
	if math.abs((vals[sl.key] or 0) - next_val) > 1e-6 then
		vals[sl.key] = next_val
		return true
	end
	return false
end

local function reset_defaults()
	cancel_style_timer()
	style_dirty = false
	vals.opacity = DEFAULTS.opacity
	vals.area = DEFAULTS.area
	vals.fontSize = DEFAULTS.fontSize
	vals.scrollDur = DEFAULTS.scrollDur
	core.send("danmaku-reset")
	core.request_render()
end

------------------------------------------------------------------------
-- 搜索输入（优先原生弹窗 → mp.input → 内联按键捕获）

local function submit_search(text)
	text_input_active = false
	local q = trim(text)
	search_text = q
	if q ~= "" then
		scroll_search = 0
		core.send("danmaku-search", q)
	end
	core.request_render()
end

local function trigger_search_input()
	local dm = dm_state()
	if dm.nativePrompt then
		text_input_active = false
		M.close()
		core.send("danmaku-search-prompt")
		return
	end
	local ok, mp_input = pcall(require, 'mp.input')
	if ok and type(mp_input) == "table" and type(mp_input.get) == "function" then
		text_input_active = false
		mp_input.get({
			prompt = "搜其他番：",
			default_text = search_text,
			submit = function(text)
				submit_search(text)
			end,
		})
		return
	end
	text_input_active = true
	core.request_render()
end

local function enter_search()
	local dm = dm_state()
	if dm.nativePrompt then
		text_input_active = false
		M.close()
		core.send("danmaku-search-prompt")
		return
	end
	view = "search"
	scroll_search = 0
	trigger_search_input()
	core.request_render()
end

------------------------------------------------------------------------
-- 生命周期与状态同步

function M.set_on_open(fn)
	on_open_cb = fn
end

function M.is_open()
	return open
end

function M.view()
	return view
end

function M.is_dragging()
	return dragging ~= nil
end

function M.is_text_input_active()
	return open and view == "search" and text_input_active
end

function M.is_slider(id)
	return id ~= nil and SLIDER_BY_ID[id] ~= nil
end

function M.contains(x, y)
	if not open or not card_rect then
		return false
	end
	return x >= card_rect.x1 and x <= card_rect.x2 and y >= card_rect.y1 and y <= card_rect.y2
end

function M.on_state_update()
	local dm = S.danmaku
	if type(dm) ~= "table" then
		return
	end
	if not dragging and not style_dirty then
		if tonumber(dm.opacity) then
			vals.opacity = clamp(math.floor(tonumber(dm.opacity) + 0.5), 10, 100)
		end
		if tonumber(dm.area) then
			vals.area = AREA_STOPS[nearest_stop_index(AREA_STOPS, dm.area)].val
		end
		if tonumber(dm.fontSize) then
			vals.fontSize = clamp(math.floor(tonumber(dm.fontSize) + 0.5), 10, 100)
		end
		if tonumber(dm.scrollDur) then
			vals.scrollDur = SPEED_STOPS[nearest_stop_index(SPEED_STOPS, dm.scrollDur)].val
		end
	end
	if type(dm.searchQuery) == "string" and dm.searchQuery ~= last_synced_query then
		last_synced_query = dm.searchQuery
		if not text_input_active then
			search_text = dm.searchQuery
		end
	end
	local eps = type(dm.episodes) == "table" and dm.episodes or {}
	scroll_source = clamp(scroll_source, 0, math.max(0, #eps - MAX_ROWS))
	local res = type(dm.searchResults) == "table" and dm.searchResults or {}
	scroll_search = clamp(scroll_search, 0, math.max(0, #res - MAX_ROWS))
end

function M.open(target_view)
	if target_view == "tune" or target_view == "source" or target_view == "search" then
		view = target_view
	elseif not open then
		view = "tune"
	end
	if on_open_cb then
		on_open_cb()
	end
	if view ~= "search" then
		text_input_active = false
	end
	open = true
	M.on_state_update()
	core.request_render()
end

function M.close()
	if not open and not dragging and not text_input_active then
		return
	end
	if style_dirty then
		send_style_now()
	end
	dragging = nil
	text_input_active = false
	open = false
	card_rect = nil
	slider_rects = {}
	core.request_render()
end

function M.toggle()
	if open then
		M.close()
	else
		M.open("tune")
	end
end

function M.reset_session()
	cancel_style_timer()
	style_dirty = false
	dragging = nil
	text_input_active = false
	open = false
	view = "tune"
	scroll_source = 0
	scroll_search = 0
	search_text = ""
	last_synced_query = ""
	card_rect = nil
	slider_rects = {}
end

------------------------------------------------------------------------
-- 输入交互（鼠标拖动、滚轮、按键）

function M.mouse_down(x, y)
	if not open then
		return false
	end
	local e = core.element_at(x, y)
	local sl = e and SLIDER_BY_ID[e.id]
	if sl then
		dragging = sl
		if apply_slider_x(sl, x) then
			schedule_style_send()
		end
		core.request_render()
		return true
	end
	return false
end

function M.mouse_move(x, _)
	if not dragging then
		return false
	end
	if apply_slider_x(dragging, x) then
		schedule_style_send()
	end
	core.request_render()
	return true
end

function M.mouse_up(x, _)
	if not dragging then
		return false
	end
	local sl = dragging
	if apply_slider_x(sl, x) then
		style_dirty = true
	end
	dragging = nil
	if style_dirty then
		send_style_now()
	end
	core.request_render()
	return true
end

function M.tap_slider(id, x)
	local sl = SLIDER_BY_ID[id]
	if not sl then
		return false
	end
	if apply_slider_x(sl, x) or style_dirty then
		send_style_now()
	end
	core.request_render()
	return true
end

function M.scroll(delta)
	if not open then
		return
	end
	local dm = dm_state()
	if view == "source" then
		local eps = type(dm.episodes) == "table" and dm.episodes or {}
		local max_off = math.max(0, #eps - MAX_ROWS)
		scroll_source = clamp(scroll_source + delta, 0, max_off)
		core.request_render()
	elseif view == "search" then
		local res = type(dm.searchResults) == "table" and dm.searchResults or {}
		local max_off = math.max(0, #res - MAX_ROWS)
		scroll_search = clamp(scroll_search + delta, 0, max_off)
		core.request_render()
	end
end

function M.key(name)
	if not open then
		return
	end
	if name == "esc" then
		M.close()
	end
end

function M.input_char(ch)
	if not M.is_text_input_active() then
		return
	end
	search_text = search_text .. ch
	core.request_render()
end

function M.input_backspace()
	if not M.is_text_input_active() then
		return
	end
	search_text = draw.drop_last_char(search_text)
	core.request_render()
end

function M.input_submit()
	if not M.is_text_input_active() then
		return
	end
	submit_search(search_text)
end

function M.input_cancel()
	if not text_input_active then
		return
	end
	text_input_active = false
	core.request_render()
end

------------------------------------------------------------------------
-- 绘制

-- 拖动「显示区域」滑块时，在视频画面上画一条横向虚线作为下界参考线
local function draw_area_guide(c)
	if not dragging or dragging.key ~= "area" then
		return
	end
	local s = core.scale()
	local gy = math.floor(S.h * vals.area + 0.5)
	local left, right = T.space.xl * s, S.w - T.space.xl * s
	local dash, gap, thick = 10 * s, 8 * s, math.max(1, 1.5 * s)
	local x = left
	while x < right do
		local x2 = math.min(right, x + dash)
		c:rect(x, gy - thick / 2, x2, gy + thick / 2, { color = T.color.text, opacity = 0.35 })
		x = x + dash + gap
	end
	local label = slider_value_text(dragging)
	c:text(left, gy - 8 * s, "弹幕区域 · " .. label, style("caption", {
		align = 1,
		color = T.color.text_secondary,
		outline = core.HALO * s,
	}))
end

local function draw_scrollbar(c, x2, y1, list_h, total, offset)
	if total <= MAX_ROWS then
		return
	end
	local s = core.scale()
	local thumb_h = math.max(20 * s, list_h * (MAX_ROWS / total))
	local max_off = total - MAX_ROWS
	local ty = y1 + (list_h - thumb_h) * (offset / max_off)
	local bar_w = 3 * s
	c:rect(x2 - bar_w, ty, x2, ty + thumb_h, { color = T.color.text_tertiary, radius = bar_w / 2 })
end

local function measure_height(dm, inner_w, s)
	if view == "tune" then
		local sliders_h = #SLIDERS * SLIDER_H + (#SLIDERS - 1) * SLIDER_GAP
		return (PAD + HEADER_H + HEADER_GAP + sliders_h + FOOTER_GAP + FOOTER_H + PAD) * s
	elseif view == "source" then
		local eps = type(dm.episodes) == "table" and dm.episodes or {}
		local list_h = #eps > 0 and (math.min(MAX_ROWS, #eps) * ROW_H) or 38
		local footer_h = (not dm.allLoaded) and (10 + 1 + 10 + 20) or 0
		return (PAD + HEADER_H + HEADER_GAP + list_h + footer_h + PAD) * s
	else
		local extra = 0
		local res = type(dm.searchResults) == "table" and dm.searchResults or {}
		if dm.searching then
			extra = 10 + 26
		elseif type(dm.searchError) == "string" and dm.searchError ~= "" then
			local err_lines = draw.wrap(dm.searchError, T.type_scale.caption.size * s, inner_w, 2)
			extra = 10 + #err_lines * 18 + 4
		elseif #res > 0 then
			extra = 10 + math.min(MAX_ROWS, #res) * ROW_H
		end
		return (PAD + HEADER_H + HEADER_GAP + INPUT_H + extra + PAD) * s
	end
end

local function draw_tune(c, dm, ix1, ix2, y)
	local s = core.scale()
	local inner_w = ix2 - ix1
	local hcy = y + HEADER_H * s / 2

	-- 右侧「更换 ›」
	local sw_id = "dm_switch_source"
	local sw_color = S.hover_id == sw_id and T.color.accent_hover or T.color.accent_on_elevated
	local sw_st = style("caption", { align = 6, color = sw_color })
	local icon_sz = 12 * s
	local sw_w = draw.text_width("更换", sw_st.size) + icon_sz + 4 * s
	c:text(ix2 - icon_sz - 2 * s, hcy, "更换", sw_st)
	c:icon("chevron_right", ix2 - icon_sz, hcy - icon_sz / 2, icon_sz, sw_color)
	core.add_element(sw_id, ix2 - sw_w - 6 * s, y, ix2 + 4 * s, y + HEADER_H * s, function()
		view = "source"
		scroll_source = 0
		core.request_render()
	end)

	-- 左侧集数 + 弹幕条数（等宽）
	local ep_label = (type(dm.epLabel) == "string" and dm.epLabel ~= "") and dm.epLabel or "未匹配"
	local meta = ""
	if dm.loading then
		meta = "载入中…"
	elseif dm.hasTrack or (tonumber(dm.count) or 0) > 0 then
		meta = fmt_count(dm.count or 0) .. " 条"
	elseif ep_label ~= "未匹配" then
		meta = "未匹配"
	end

	local left_avail = inner_w - sw_w - 10 * s
	local meta_st = style("caption", { align = 4, color = T.color.text_secondary, font = MONO })
	local meta_w = meta ~= "" and (draw.text_width(meta, meta_st.size) + 8 * s) or 0
	local ep_st = style("label", { align = 4, color = T.color.text })
	local ep_text = one_line(ep_label, ep_st.size, math.max(40 * s, left_avail - meta_w))
	c:text(ix1, hcy, ep_text, ep_st)
	if meta ~= "" then
		local mx = ix1 + draw.text_width(ep_text, ep_st.size) + 8 * s
		c:text(mx, hcy, meta, meta_st)
	end

	-- 4 个控制中心风格粗轨胶囊滑块
	local sy = y + (HEADER_H + HEADER_GAP) * s
	for _, sl in ipairs(SLIDERS) do
		local sy2 = sy + SLIDER_H * s
		local scy = (sy + sy2) / 2
		local r = SLIDER_R * s
		local hovered = S.hover_id == sl.id or (dragging and dragging.id == sl.id)
		c:rect(ix1, sy, ix2, sy2, { color = T.color.glass_light, radius = r })
		local frac = slider_fill_frac(sl)
		local fill_w = math.max(r * 2, inner_w * frac)
		c:rect(ix1, sy, ix1 + math.min(inner_w, fill_w), sy2, {
			color = T.color.text,
			opacity = 0.22,
			radius = r,
		})
		if hovered then
			c:stroke_rect(ix1, sy, ix2, sy2, { width = math.max(1, s), color = T.color.glass_light_border, radius = r })
		end
		c:text(ix1 + 12 * s, scy, sl.label, style("label", { align = 4, color = T.color.text }))
		local val_text, is_mono = slider_value_text(sl)
		c:text(ix2 - 12 * s, scy, val_text, style("caption", {
			align = 6,
			color = T.color.text,
			font = is_mono and MONO or FONT,
		}))
		slider_rects[sl.id] = { x1 = ix1, x2 = ix2 }
		core.add_element(sl.id, ix1, sy, ix2, sy2, nil)
		sy = sy2 + SLIDER_GAP * s
	end

	-- 底部右侧「恢复默认」
	local fy = sy - SLIDER_GAP * s + FOOTER_GAP * s
	local fcy = fy + FOOTER_H * s / 2
	local reset_id = "dm_reset"
	local reset_st = style("caption", {
		align = 6,
		color = S.hover_id == reset_id and T.color.text or T.color.text_secondary,
	})
	local rw = draw.text_width("恢复默认", reset_st.size) + 8 * s
	c:text(ix2, fcy, "恢复默认", reset_st)
	core.add_element(reset_id, ix2 - rw, fy, ix2 + 4 * s, fy + FOOTER_H * s, reset_defaults)
end

local function draw_source(c, dm, ix1, ix2, y)
	local s = core.scale()
	local inner_w = ix2 - ix1
	local hcy = y + HEADER_H * s / 2

	-- 左侧「‹ 弹幕调节」
	local back_id = "dm_back_tune"
	local back_color = S.hover_id == back_id and T.color.accent_hover or T.color.accent_on_elevated
	local back_st = style("caption", { align = 4, color = back_color })
	local chev = 13 * s
	local back_w = chev + 2 * s + draw.text_width("弹幕调节", back_st.size)
	c:icon("chevron_left", ix1 - 2 * s, hcy - chev / 2, chev, back_color)
	c:text(ix1 + chev, hcy, "弹幕调节", back_st)
	core.add_element(back_id, ix1 - 4 * s, y, ix1 + back_w + 6 * s, y + HEADER_H * s, function()
		view = "tune"
		core.request_render()
	end)

	-- 右侧「搜其他番」
	local srch_id = "dm_open_search"
	local srch_color = S.hover_id == srch_id and T.color.text or T.color.text_secondary
	local srch_st = style("caption", { align = 6, color = srch_color })
	local sicon = 13 * s
	local srch_text_w = draw.text_width("搜其他番", srch_st.size)
	local srch_w = sicon + 4 * s + srch_text_w
	c:icon("search", ix2 - srch_w, hcy - sicon / 2, sicon, srch_color)
	c:text(ix2, hcy, "搜其他番", srch_st)
	core.add_element(srch_id, ix2 - srch_w - 6 * s, y, ix2 + 4 * s, y + HEADER_H * s, enter_search)

	-- 剧集列表
	local ly = y + (HEADER_H + HEADER_GAP) * s
	local eps = type(dm.episodes) == "table" and dm.episodes or {}
	if #eps == 0 then
		local ecy = ly + 19 * s
		c:text(ix1, ecy, "暂无缓存剧集", style("caption", { align = 4, color = T.color.text_secondary }))
		local act_id = "dm_empty_search"
		local act_color = S.hover_id == act_id and T.color.accent_hover or T.color.accent_on_elevated
		local act_st = style("caption", { align = 6, color = act_color })
		local aw = draw.text_width("搜其他番", act_st.size) + 8 * s
		c:text(ix2, ecy, "搜其他番", act_st)
		core.add_element(act_id, ix2 - aw, ly, ix2 + 4 * s, ly + 38 * s, enter_search)
		ly = ly + 38 * s
	else
		local visible = math.min(MAX_ROWS, #eps)
		scroll_source = clamp(scroll_source, 0, math.max(0, #eps - MAX_ROWS))
		local has_bar = #eps > MAX_ROWS
		local row_x2 = has_bar and (ix2 - 7 * s) or ix2
		local list_start = ly
		for idx = 1, visible do
			local ep_idx = scroll_source + idx
			local ep = eps[ep_idx]
			local ry1, ry2 = ly, ly + ROW_H * s
			local rcy = (ry1 + ry2) / 2
			local row_id = "dm_ep_" .. tostring(ep_idx)
			local active = ep.id ~= nil and ep.id ~= 0 and ep.id == dm.episodeId
			if active then
				c:rect(ix1, ry1 + 1 * s, row_x2, ry2 - 1 * s, { color = T.color.accent_dim, radius = T.radius.sm * s })
			elseif S.hover_id == row_id then
				c:rect(ix1, ry1 + 1 * s, row_x2, ry2 - 1 * s, { color = T.color.row_hover, radius = T.radius.sm * s })
			end
			local num_str = tostring(ep.num or "")
			c:text(ix1 + 8 * s, rcy, num_str, style("caption", {
				align = 4,
				color = active and T.color.accent_on_elevated or T.color.text_secondary,
				font = MONO,
			}))
			local title_x = ix1 + 36 * s
			local right_pad = active and 26 * s or 8 * s
			local title_raw = (type(ep.title) == "string" and ep.title ~= "") and ep.title or ("第 " .. num_str .. " 集")
			local title_st = style("label", { align = 4, color = T.color.text })
			local title_txt = one_line(title_raw, title_st.size, math.max(40 * s, (row_x2 - right_pad) - title_x))
			c:text(title_x, rcy, title_txt, title_st)
			if active then
				c:icon("check", row_x2 - 22 * s, rcy - 7.5 * s, 15 * s, T.color.accent_on_elevated)
			end
			local target_id = ep.id
			core.add_element(row_id, ix1, ry1, row_x2, ry2, function()
				if target_id ~= nil then
					core.send("danmaku-source", tostring(target_id))
				end
				view = "tune"
				core.request_render()
			end)
			ly = ry2
		end
		if has_bar then
			draw_scrollbar(c, ix2, list_start + 2 * s, (visible * ROW_H - 4) * s, #eps, scroll_source)
		end
	end

	-- 底部加载全部剧集（仅当 allLoaded == false）
	if not dm.allLoaded then
		local sep_y = ly + 10 * s
		c:rect(ix1, sep_y, ix2, sep_y + math.max(1, s), { color = T.color.hairline })
		local fy = sep_y + 11 * s
		local fcy = fy + 10 * s
		c:text(ix1, fcy, "已缓存正片", style("caption", { align = 4, color = T.color.text_secondary }))
		if dm.loadingAll then
			c:text(ix2, fcy, "载入中…", style("caption", { align = 6, color = T.color.text_secondary }))
		else
			local load_id = "dm_load_all"
			local load_color = S.hover_id == load_id and T.color.accent_hover or T.color.accent_on_elevated
			local load_st = style("caption", { align = 6, color = load_color })
			local lw = draw.text_width("载入全部剧集", load_st.size) + 8 * s
			c:text(ix2, fcy, "载入全部剧集", load_st)
			core.add_element(load_id, ix2 - lw, fy - 4 * s, ix2 + 4 * s, fy + 24 * s, function()
				core.send("danmaku-load-all")
				core.request_render()
			end)
		end
	end
end

local function draw_search(c, dm, ix1, ix2, y)
	local s = core.scale()
	local inner_w = ix2 - ix1
	local hcy = y + HEADER_H * s / 2

	-- 左侧「‹ 返回选集」
	local back_id = "dm_back_source"
	local back_color = S.hover_id == back_id and T.color.accent_hover or T.color.accent_on_elevated
	local back_st = style("caption", { align = 4, color = back_color })
	local chev = 13 * s
	local back_w = chev + 2 * s + draw.text_width("返回选集", back_st.size)
	c:icon("chevron_left", ix1 - 2 * s, hcy - chev / 2, chev, back_color)
	c:text(ix1 + chev, hcy, "返回选集", back_st)
	core.add_element(back_id, ix1 - 4 * s, y, ix1 + back_w + 6 * s, y + HEADER_H * s, function()
		text_input_active = false
		view = "source"
		core.request_render()
	end)

	-- 搜索输入框
	local by1 = y + (HEADER_H + HEADER_GAP) * s
	local by2 = by1 + INPUT_H * s
	local bcy = (by1 + by2) / 2
	local box_id = "dm_search_box"
	local border_c = text_input_active and T.color.focus_ring
		or (S.hover_id == box_id and T.color.glass_heavy_border or T.color.glass_light_border)
	c:rect(ix1, by1, ix2, by2, {
		color = T.color.glass_light,
		radius = SLIDER_R * s,
		border = math.max(1, s),
		border_color = border_c,
	})
	c:icon("search", ix1 + 10 * s, bcy - 7.5 * s, 15 * s, T.color.text_secondary)
	local text_x = ix1 + 32 * s
	local text_w = ix2 - text_x - 10 * s
	if search_text ~= "" or text_input_active then
		local display = search_text .. (text_input_active and "|" or "")
		local st = style("label", { align = 4, color = T.color.text })
		c:text(text_x, bcy, one_line(display, st.size, text_w), st)
	else
		local st = style("caption", { align = 4, color = T.color.text_tertiary })
		c:text(text_x, bcy, one_line("输入番剧名，按回车搜索", st.size, text_w), st)
	end
	core.add_element(box_id, ix1, by1, ix2, by2, trigger_search_input)

	-- 结果区：仅在搜索中 / 报错 / 有结果时渲染，空态不写提示文案
	local ry = by2 + 10 * s
	local res = type(dm.searchResults) == "table" and dm.searchResults or {}
	if dm.searching then
		c:text(ix1 + 4 * s, ry + 13 * s, "搜索中…", style("caption", { align = 4, color = T.color.text_secondary }))
	elseif type(dm.searchError) == "string" and dm.searchError ~= "" then
		local err_st = style("caption", { align = 7, color = T.color.error_on_elevated })
		local lines = draw.wrap(dm.searchError, err_st.size, inner_w, 2)
		for i, line in ipairs(lines) do
			c:text(ix1 + 4 * s, ry + (i - 1) * 18 * s, line, err_st)
		end
	elseif #res > 0 then
		local visible = math.min(MAX_ROWS, #res)
		scroll_search = clamp(scroll_search, 0, math.max(0, #res - MAX_ROWS))
		local has_bar = #res > MAX_ROWS
		local row_x2 = has_bar and (ix2 - 7 * s) or ix2
		local list_start = ry
		for idx = 1, visible do
			local r_idx = scroll_search + idx
			local item = res[r_idx]
			local y1, y2 = ry, ry + ROW_H * s
			local rcy = (y1 + y2) / 2
			local row_id = "dm_res_" .. tostring(r_idx)
			if S.hover_id == row_id then
				c:rect(ix1, y1 + 1 * s, row_x2, y2 - 1 * s, { color = T.color.row_hover, radius = T.radius.sm * s })
			end
			local ep_n = tonumber(item.episodes) or 0
			local count_txt = ep_n > 0 and (tostring(math.floor(ep_n)) .. " 集") or ""
			local count_st = style("caption", { align = 6, color = T.color.text_secondary })
			local count_w = count_txt ~= "" and (draw.text_width(count_txt, count_st.size) + 12 * s) or 8 * s
			local title_st = style("label", { align = 4, color = T.color.text })
			local title_txt = one_line(item.title or "", title_st.size, math.max(40 * s, (row_x2 - count_w) - (ix1 + 8 * s)))
			c:text(ix1 + 8 * s, rcy, title_txt, title_st)
			if count_txt ~= "" then
				c:text(row_x2 - 8 * s, rcy, count_txt, count_st)
			end
			local anime_id = item.dandanAnimeId or 0
			local bgm_id = item.bgmId or 0
			local anime_title = tostring(item.title or "")
			core.add_element(row_id, ix1, y1, row_x2, y2, function()
				text_input_active = false
				core.send("danmaku-pick-anime", tostring(anime_id), tostring(bgm_id), anime_title)
				view = "source"
				scroll_source = 0
				core.request_render()
			end)
			ry = y2
		end
		if has_bar then
			draw_scrollbar(c, ix2, list_start + 2 * s, (visible * ROW_H - 4) * s, #res, scroll_search)
		end
	end
end

function M.draw(c)
	if not open then
		card_rect = nil
		slider_rects = {}
		return
	end
	draw_area_guide(c)

	local s = core.scale()
	local dm = dm_state()
	local w = math.min(CARD_W * s, S.w - 2 * T.space.xl * s)
	local x2 = S.w - T.space.xl * s
	local x1 = x2 - w
	local inner_w = w - 2 * PAD * s
	local h = measure_height(dm, inner_w, s)
	local seek_cy = select(3, seekbar.geometry())
	local y2 = seek_cy - POPOVER_ABOVE_SEEK * s
	local y1 = math.max(T.space.md * s, y2 - h)
	y2 = y1 + h

	card_rect = { x1 = x1, y1 = y1, x2 = x2, y2 = y2 }
	slider_rects = {}

	c:rect(x1, y1, x2, y2, {
		color = T.color.popover,
		radius = T.radius.lg * s,
		border = math.max(1, s),
		border_color = T.color.popover_border,
	})
	-- 登记卡片底板兜底热区，阻止卡片内留白区域的点击穿透到底下进度条或下一集卡片
	core.add_element("dm_card_bg", x1, y1, x2, y2, nil)

	local ix1, ix2, iy = x1 + PAD * s, x2 - PAD * s, y1 + PAD * s
	if view == "tune" then
		draw_tune(c, dm, ix1, ix2, iy)
	elseif view == "source" then
		draw_source(c, dm, ix1, ix2, iy)
	else
		draw_search(c, dm, ix1, ix2, iy)
	end
end

return M
