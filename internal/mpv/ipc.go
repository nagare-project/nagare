package mpv

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// commandTimeout 是单条 IPC 命令等待响应的上限（变量只为测试能缩短它）。
var commandTimeout = 5 * time.Second

// maxIPCLine 是单行 JSON 的读取上限（track-list 等属性可能很大）。
const maxIPCLine = 2 * 1024 * 1024

// noResponseError 是「mpv 在时限内没应答」：卡死的 mpv 对后面的命令也不会应答，
// 要连发几条命令的调用方据此提前收手，而不是逐条等满超时。
type noResponseError struct{ msg string }

func (e *noResponseError) Error() string { return e.msg }

// isNoResponse 报告 err 是不是 mpv 没应答造成的。
func isNoResponse(err error) bool {
	var nr *noResponseError
	return errors.As(err, &nr)
}

// ipcRequest 是发往 mpv 的一条命令。
type ipcRequest struct {
	Command   []any `json:"command"`
	RequestID int64 `json:"request_id"`
}

// ipcMessage 是 mpv 发来的一行 JSON 的统一形状：
// 带 request_id 的是命令响应；带 event 的是事件推送（无 request_id）。
type ipcMessage struct {
	RequestID int64           `json:"request_id"`
	Error     string          `json:"error"`
	Data      json.RawMessage `json:"data"`
	Event     string          `json:"event"`
	ID        int64           `json:"id"`     // observe_property 注册时给的观察 id
	Name      string          `json:"name"`   // property-change 的属性名
	Reason    string          `json:"reason"` // end-file 的结束原因
	Args      []string        `json:"args"`   // client-message 的参数（脚本 script-message 发来的）
}

// ipcConn 管一条到 mpv 的 IPC 连接：请求/响应配对、事件回调、断开收敛。
type ipcConn struct {
	conn    net.Conn
	writeMu sync.Mutex // 序列化对 socket 的写

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan ipcMessage // request_id → 等待响应的调用方
	closed  bool

	// onEvent 在读循环 goroutine 内同步调用，实现不得阻塞。
	onEvent func(ipcMessage)
	// onDisconnect 在读循环退出（EOF / 读错误 / 主动关闭）后恰好调用一次；
	// err 为 nil 表示对端正常关闭（EOF）。
	onDisconnect func(error)
}

func newIPCConn(conn net.Conn, onEvent func(ipcMessage), onDisconnect func(error)) *ipcConn {
	return &ipcConn{
		conn:         conn,
		pending:      make(map[int64]chan ipcMessage),
		onEvent:      onEvent,
		onDisconnect: onDisconnect,
	}
}

// call 发送命令并等待配对的响应，超时上限 commandTimeout。返回响应的 data 字段。
func (c *ipcConn) call(cmd ...any) (json.RawMessage, error) {
	return c.callTimeout(commandTimeout, cmd...)
}

func (c *ipcConn) callTimeout(timeout time.Duration, cmd ...any) (json.RawMessage, error) {
	return c.send(timeout, fmt.Sprintf("%v", cmd), cmd)
}

// callRedacted 与 call 相同，但错误里只写命令名、不写参数：参数里有流端点地址时用它 ——
// 地址里的能力段等同凭证，不能经错误流进日志与界面。mpv 自己的错误文字照常保留。
func (c *ipcConn) callRedacted(cmd ...any) (json.RawMessage, error) {
	label := "[…]"
	if len(cmd) > 0 {
		label = fmt.Sprintf("[%v …]", cmd[0])
	}
	return c.send(commandTimeout, label, cmd)
}

// send 是 call 的本体；label 是错误信息里描述这条命令的文字。
func (c *ipcConn) send(timeout time.Duration, label string, cmd []any) (json.RawMessage, error) {
	id, ch, err := c.register()
	if err != nil {
		return nil, fmt.Errorf("mpv 连接已断开，无法发送命令 %s：%w", label, err)
	}
	defer c.unregister(id)

	payload, err := json.Marshal(ipcRequest{Command: cmd, RequestID: id})
	if err != nil {
		return nil, fmt.Errorf("序列化 mpv 命令 %s 失败：%w", label, err)
	}
	if err := c.writeLine(payload); err != nil {
		return nil, fmt.Errorf("向 mpv 发送命令 %s 失败（连接可能已断开）：%w", label, err)
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, errors.New("mpv 连接在等待响应时断开，命令未完成；请重新发起播放")
		}
		if msg.Error != "" && msg.Error != "success" {
			return nil, fmt.Errorf("mpv 拒绝命令 %s：%s", label, msg.Error)
		}
		return msg.Data, nil
	case <-time.After(timeout):
		return nil, &noResponseError{msg: fmt.Sprintf("mpv 在 %s 内未响应命令 %s，播放器可能已卡死；可关闭播放器后重试", timeout, label)}
	}
}

type batchEntry struct {
	id    int64
	ch    chan ipcMessage
	label string
}

// callBatch 在单次 Write 内批量发送多条命令，共享单个 commandTimeout 限时等待响应。
// 任意一条失败或连接断开时立即返回，defer 清理所有已登记的 request_id。
func (c *ipcConn) callBatch(cmds [][]any) error {
	if len(cmds) == 0 {
		return nil
	}
	entries := make([]batchEntry, 0, len(cmds))
	defer func() {
		for _, e := range entries {
			c.unregister(e.id)
		}
	}()

	var buf bytes.Buffer
	for _, cmd := range cmds {
		label := fmt.Sprintf("%v", cmd)
		id, ch, err := c.register()
		if err != nil {
			return fmt.Errorf("mpv 连接已断开，无法发送命令 %s：%w", label, err)
		}
		entries = append(entries, batchEntry{id: id, ch: ch, label: label})
		payload, err := json.Marshal(ipcRequest{Command: cmd, RequestID: id})
		if err != nil {
			return fmt.Errorf("序列化 mpv 命令 %s 失败：%w", label, err)
		}
		buf.Write(payload)
		buf.WriteByte('\n')
	}

	if err := c.writeRaw(buf.Bytes()); err != nil {
		return fmt.Errorf("向 mpv 批量发送命令失败（连接可能已断开）：%w", err)
	}

	timer := time.NewTimer(commandTimeout)
	defer timer.Stop()

	for _, e := range entries {
		select {
		case msg, ok := <-e.ch:
			if !ok {
				return errors.New("mpv 连接在等待响应时断开，命令未完成；请重新发起播放")
			}
			if msg.Error != "" && msg.Error != "success" {
				return fmt.Errorf("mpv 拒绝命令 %s：%s", e.label, msg.Error)
			}
		case <-timer.C:
			return &noResponseError{msg: fmt.Sprintf("mpv 在 %s 内未响应命令 %s，播放器可能已卡死；可关闭播放器后重试", commandTimeout, e.label)}
		}
	}
	return nil
}

// register 分配 request_id 并登记等待通道；连接已关闭时返回错误。
func (c *ipcConn) register() (int64, chan ipcMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, nil, errors.New("IPC 连接已关闭")
	}
	c.nextID++
	id := c.nextID
	ch := make(chan ipcMessage, 1) // 带缓冲：读循环投递时永不阻塞
	c.pending[id] = ch
	return id, ch, nil
}

func (c *ipcConn) unregister(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *ipcConn) writeLine(payload []byte) error {
	return c.writeRaw(append(payload, '\n'))
}

func (c *ipcConn) writeRaw(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err := c.conn.Write(data)
	return err
}

// readLoop 逐行读取 mpv 输出：事件交给 onEvent，响应按 request_id 派发。
// 循环退出（EOF、读错误、shutdown 关闭连接）即触发断开收敛。
func (c *ipcConn) readLoop() {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 0, 64*1024), maxIPCLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg ipcMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			// mpv 的 IPC 协议保证逐行 JSON，实际只有超长被截断才会走到这里，
			// 而截断会让 Scanner 直接报 ErrTooLong 退出循环。单行解析失败不足以
			// 判定整条连接失效，跳过该行；连接级错误统一由循环退出路径上抛。
			continue
		}
		if msg.Event != "" {
			c.onEvent(msg)
			continue
		}
		c.dispatch(msg)
	}

	var reason error
	if err := sc.Err(); err != nil {
		reason = fmt.Errorf("读取 mpv IPC 数据失败：%w", err)
	}
	c.shutdown(reason)
}

// dispatch 把命令响应投递给等待的调用方；无人等待（如已超时放弃）则丢弃。
func (c *ipcConn) dispatch(msg ipcMessage) {
	c.mu.Lock()
	ch, ok := c.pending[msg.RequestID]
	if ok {
		delete(c.pending, msg.RequestID)
	}
	c.mu.Unlock()
	if ok {
		ch <- msg // 缓冲为 1 且登记后只投递一次，不会阻塞
	}
}

// shutdown 收敛连接：标记关闭、唤醒所有挂起的调用、关闭底层连接，
// 然后恰好一次地通知 onDisconnect。可被读循环与外部并发调用，幂等。
func (c *ipcConn) shutdown(reason error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	for id, ch := range c.pending {
		delete(c.pending, id)
		close(ch) // 挂起的 call 立即返回错误，不用干等超时
	}
	c.mu.Unlock()

	_ = c.conn.Close() // 促使读循环退出；重复关闭的错误无意义，忽略
	if c.onDisconnect != nil {
		c.onDisconnect(reason)
	}
}
