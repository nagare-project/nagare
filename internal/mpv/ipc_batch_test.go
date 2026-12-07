package mpv

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCallBatchSingleWriteAndOrder(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()

	ic := newIPCConn(client, func(ipcMessage) {}, nil)
	go ic.readLoop()
	defer ic.shutdown(nil)

	rawCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		n, err := server.Read(buf)
		if err != nil {
			return
		}
		rawCh <- string(buf[:n])
		var reqs []ipcRequest
		for _, line := range splitNonEmptyLines(string(buf[:n])) {
			var req ipcRequest
			if err := json.Unmarshal([]byte(line), &req); err == nil {
				reqs = append(reqs, req)
			}
		}
		for _, req := range reqs {
			b, _ := json.Marshal(map[string]any{"request_id": req.RequestID, "error": "success"})
			_, _ = server.Write(append(b, '\n'))
		}
	}()

	cmds := [][]any{
		{"observe_property", 1, "time-pos"},
		{"observe_property", 2, "pause"},
		{"observe_property", 3, "duration"},
		{"observe_property", 4, "eof-reached"},
	}
	require.NoError(t, ic.callBatch(cmds))

	lines := splitNonEmptyLines(<-rawCh)
	assert.Len(t, lines, 4, "四条 observe_property 应在单次 Write 内合并发出")

	ic.mu.Lock()
	assert.Empty(t, ic.pending)
	ic.mu.Unlock()
}

func TestCallBatchRejectsMidBatchAndUnregistersAllPending(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()

	ic := newIPCConn(client, func(ipcMessage) {}, nil)
	go ic.readLoop()
	defer ic.shutdown(nil)

	go func() {
		sc := bufio.NewScanner(server)
		for i := 0; i < 4 && sc.Scan(); i++ {
			var req ipcRequest
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			// 只应答第 1 条成功、第 2 条拒绝；故意不应答第 3、4 条，验证立刻返回且无 pending 泄漏
			if i == 0 {
				b, _ := json.Marshal(map[string]any{"request_id": req.RequestID, "error": "success"})
				_, _ = server.Write(append(b, '\n'))
			} else if i == 1 {
				b, _ := json.Marshal(map[string]any{"request_id": req.RequestID, "error": "property not found"})
				_, _ = server.Write(append(b, '\n'))
			}
		}
	}()

	start := time.Now()
	err := ic.callBatch([][]any{
		{"observe_property", 1, "time-pos"},
		{"observe_property", 2, "pause"},
		{"observe_property", 3, "duration"},
		{"observe_property", 4, "eof-reached"},
	})
	require.ErrorContains(t, err, "property not found")
	assert.Less(t, time.Since(start), time.Second, "第 2 条被拒后应立刻返回，不得干等后续响应")

	ic.mu.Lock()
	assert.Empty(t, ic.pending, "中途失败必须清理其余已登记 request_id")
	ic.mu.Unlock()
}

func TestCallBatchDisconnectReturnsImmediatelyAndUnregistersAll(t *testing.T) {
	client, server := net.Pipe()

	ic := newIPCConn(client, func(ipcMessage) {}, nil)
	go ic.readLoop()
	defer ic.shutdown(nil)

	go func() {
		sc := bufio.NewScanner(server)
		if sc.Scan() {
			var req ipcRequest
			if err := json.Unmarshal(sc.Bytes(), &req); err == nil {
				b, _ := json.Marshal(map[string]any{"request_id": req.RequestID, "error": "success"})
				_, _ = server.Write(append(b, '\n'))
			}
		}
		_ = server.Close()
	}()

	start := time.Now()
	err := ic.callBatch([][]any{
		{"observe_property", 1, "time-pos"},
		{"observe_property", 2, "pause"},
		{"observe_property", 3, "duration"},
		{"observe_property", 4, "eof-reached"},
	})
	require.ErrorContains(t, err, "断开")
	assert.Less(t, time.Since(start), time.Second)

	ic.mu.Lock()
	assert.Empty(t, ic.pending)
	ic.mu.Unlock()
}

func TestCallBatchSharedTimeoutDoesNotMultiply(t *testing.T) {
	prev := commandTimeout
	commandTimeout = 120 * time.Millisecond
	t.Cleanup(func() { commandTimeout = prev })

	client, server := net.Pipe()
	defer server.Close()

	ic := newIPCConn(client, func(ipcMessage) {}, nil)
	go ic.readLoop()
	defer ic.shutdown(nil)

	// 消费请求但不回任何响应，验证 4 条命令共享单个 commandTimeout（不会放大为 4×）
	go func() {
		sc := bufio.NewScanner(server)
		for sc.Scan() {
		}
	}()

	start := time.Now()
	err := ic.callBatch([][]any{
		{"observe_property", 1, "time-pos"},
		{"observe_property", 2, "pause"},
		{"observe_property", 3, "duration"},
		{"observe_property", 4, "eof-reached"},
	})
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.True(t, isNoResponse(err))
	assert.GreaterOrEqual(t, elapsed, 100*time.Millisecond)
	assert.Less(t, elapsed, 350*time.Millisecond, "批量命令必须共享单次超时，不得叠加为 4×")

	ic.mu.Lock()
	assert.Empty(t, ic.pending)
	ic.mu.Unlock()
}

func TestPlayerPID(t *testing.T) {
	var nilPlayer *Player
	assert.Equal(t, 0, nilPlayer.PID())

	f := newFakeMPV(t)
	attached := attachTestPlayer(t, f, "/fake/a.mkv")
	assert.Equal(t, 0, attached.PID())

	withProc := &Player{proc: &exec.Cmd{Process: &os.Process{Pid: 4242}}}
	assert.Equal(t, 4242, withProc.PID())
}

func splitNonEmptyLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
