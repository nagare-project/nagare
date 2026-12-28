package transfer

import (
	"strings"
	"sync"
	"time"
)

const (
	StallDiagnosingAfter = 15 * time.Second
	StallNoPeersAfter    = 20 * time.Second

	ErrCodeNoPeers            = "ERR_NO_PEERS"
	ErrCodeTrackerUnreachable = "ERR_TRACKER_UNREACHABLE"
	ErrCodeEngineError        = "ERR_ENGINE_ERROR"
)

// StallSample captures one observation of a job for stall diagnostics.
type StallSample struct {
	JobID           string
	Phase           string
	BytesDone       int64
	LivePeers       int
	ConnectingPeers int
	QueuedPeers     int
	ThrottledPaused bool
	Suspended       bool
	TrackerFailed   bool
	DiskFull        bool
}

// StallDiagnosis describes the user-facing diagnostic state for a job.
type StallDiagnosis struct {
	Diagnosing bool
	ErrorCode  string
	Hint       string
}

type stallState struct {
	lastBytes int64
	stallFrom time.Time
	hasInit   bool
}

// StallMonitor tracks stall elapsed time ONLY during active, unthrottled,
// non-suspended downloading so checking/paused/committing/throttled waits never
// trigger false ERR_NO_PEERS diagnostics.
type StallMonitor struct {
	mu     sync.Mutex
	now    func() time.Time
	states map[string]*stallState
}

func NewStallMonitor() *StallMonitor {
	return &StallMonitor{
		now:    time.Now,
		states: map[string]*stallState{},
	}
}

func (m *StallMonitor) Observe(s StallSample) StallDiagnosis {
	if s.DiskFull {
		m.Reset(s.JobID)
		return StallDiagnosis{ErrorCode: ErrCodeDiskFull, Hint: "磁盘空间不足，请清理空间后手动继续"}
	}
	if s.TrackerFailed {
		m.Reset(s.JobID)
		return StallDiagnosis{ErrorCode: ErrCodeTrackerUnreachable, Hint: "Tracker 连接失败，可稍后重试或更换其他资源"}
	}
	// Never count checking, paused, committing, done, throttled-pause, or suspended time.
	if s.Phase != PhaseDownloading || s.ThrottledPaused || s.Suspended {
		m.Reset(s.JobID)
		return StallDiagnosis{}
	}

	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.states[s.JobID]
	if st == nil || !st.hasInit {
		m.states[s.JobID] = &stallState{lastBytes: s.BytesDone, stallFrom: now, hasInit: true}
		return StallDiagnosis{}
	}
	if s.BytesDone != st.lastBytes {
		// Reset stall clock on progress OR rollback (e.g. piece recheck).
		st.lastBytes = s.BytesDone
		st.stallFrom = now
		return StallDiagnosis{}
	}
	elapsed := now.Sub(st.stallFrom)
	if elapsed >= StallNoPeersAfter && s.LivePeers == 0 && s.ConnectingPeers == 0 && s.QueuedPeers == 0 {
		return StallDiagnosis{
			Diagnosing: true,
			ErrorCode:  ErrCodeNoPeers,
			Hint:       "长时间未连接到可用节点，建议更换其他资源",
		}
	}
	if elapsed >= StallDiagnosingAfter {
		return StallDiagnosis{
			Diagnosing: true,
			Hint:       "当前暂无下载进度，正在诊断节点与网络状态",
		}
	}
	return StallDiagnosis{}
}

func (m *StallMonitor) Reset(jobID string) {
	m.mu.Lock()
	delete(m.states, jobID)
	m.mu.Unlock()
}

// ClassifyEngineError maps raw engine error messages into stable error codes.
func ClassifyEngineError(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "no space left") || strings.Contains(lower, "disk_full") || strings.Contains(lower, "enospc"):
		return ErrCodeDiskFull
	case strings.Contains(lower, "tracker"):
		return ErrCodeTrackerUnreachable
	default:
		return ""
	}
}

// ActivePoller enforces <= 1 req/s/task, zero overlapping in-flight requests per task,
// and exponential backoff on transient errors.
type ActivePoller struct {
	mu       sync.Mutex
	now      func() time.Time
	interval time.Duration
	inFlight map[string]bool
	nextAt   map[string]time.Time
	failures map[string]int
}

func NewActivePoller() *ActivePoller {
	return NewActivePollerWithInterval(time.Second)
}

func NewActivePollerWithInterval(interval time.Duration) *ActivePoller {
	if interval <= 0 {
		interval = time.Second
	}
	return &ActivePoller{
		now:      time.Now,
		interval: interval,
		inFlight: map[string]bool{},
		nextAt:   map[string]time.Time{},
		failures: map[string]int{},
	}
}

// TryAcquire reserves permission to poll jobID. Returns false if a request is already
// in flight or within the 1s / backoff window.
func (p *ActivePoller) TryAcquire(jobID string) bool {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight[jobID] {
		return false
	}
	if next, ok := p.nextAt[jobID]; ok && now.Before(next) {
		return false
	}
	p.inFlight[jobID] = true
	return true
}

// Release finishes an in-flight poll, scheduling the next allowed time with backoff on error.
func (p *ActivePoller) Release(jobID string, err error) {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.inFlight, jobID)
	if err == nil {
		delete(p.failures, jobID)
		p.nextAt[jobID] = now.Add(p.interval)
		return
	}
	f := p.failures[jobID] + 1
	p.failures[jobID] = f
	delay := time.Second << min(f, 5)
	if delay > 30*time.Second {
		delay = 30 * time.Second
	}
	p.nextAt[jobID] = now.Add(delay)
}

// IsInFlight reports whether jobID currently has an active reservation.
func (p *ActivePoller) IsInFlight(jobID string) bool {
	p.mu.Lock()
	v := p.inFlight[jobID]
	p.mu.Unlock()
	return v
}

// Forget removes tracking state for a removed or completed job.
func (p *ActivePoller) Forget(jobID string) {
	p.mu.Lock()
	delete(p.inFlight, jobID)
	delete(p.nextAt, jobID)
	delete(p.failures, jobID)
	p.mu.Unlock()
}
