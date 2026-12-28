package transfer

import (
	"math"
	"runtime"
	"sort"
	"sync"
	"time"
)

const (
	// PlaybackThrottlePercent caps download-scope rate to 12% of reference while streaming.
	PlaybackThrottlePercent = 12
	// MinActiveBlockBps is the floor below which scheduling pauses instead of sending 0 (unlimited).
	MinActiveBlockBps int64 = 16 * 1024
	// MaxEngineRateBps matches Rust's u32::MAX bps validation boundary.
	MaxEngineRateBps int64 = math.MaxUint32
	// DefaultRateSampleWindow is the 30s pre-playback steady-state sampling window.
	DefaultRateSampleWindow = 30 * time.Second
	// MinRateApplyInterval enforces at most 1 limit adjustment per second.
	MinRateApplyInterval = time.Second

	DefaultDesktopFallbackDownBps int64 = 512 * 1024
	DefaultAndroidFallbackDownBps int64 = 256 * 1024
	DefaultFallbackUpBps          int64 = 64 * 1024
)

// RateLimitTarget represents the computed download-scope bandwidth budget.
// When PauseDownload is true, DownBps and UpBps are guaranteed nil (never 0 or < MinActiveBlockBps).
type RateLimitTarget struct {
	// DownBps / UpBps are nil when unlimited (no playback lease and no user cap) or when PauseDownload is true.
	DownBps       *int64
	UpBps         *int64
	PauseDownload bool
	Estimated     bool
}

type rateSample struct {
	at      time.Time
	downBps int64
	upBps   int64
}

// RateLimitArbiter coordinates playback generation leases and 12% download-scope throttling.
// Local file playback never acquires a lease.
type RateLimitArbiter struct {
	mu      sync.Mutex
	applyMu sync.Mutex

	isAndroid bool
	now       func() time.Time
	applyFn   func(target RateLimitTarget)

	// User-configured positive caps (nil = unlimited).
	userDownCap *int64
	userUpCap   *int64

	// Active playback lease generation (0 = no active torrent playback)
	// and high-water released generation to reject late Acquire callbacks.
	leaseGen       uint64
	maxReleasedGen uint64
	activeEngines  int

	samples []rateSample

	lastApplyAt time.Time
	lastApplied RateLimitTarget
	hasApplied  bool
	flushTimer  *time.Timer
	closed      bool
}

// NewRateLimitArbiter creates an arbiter with optional apply callback.
func NewRateLimitArbiter(applyFn func(RateLimitTarget)) *RateLimitArbiter {
	return &RateLimitArbiter{
		isAndroid:     runtime.GOOS == "android",
		now:           time.Now,
		applyFn:       applyFn,
		activeEngines: 1,
	}
}

// Close stops any pending deferred flush timer.
func (a *RateLimitArbiter) Close() {
	a.mu.Lock()
	a.closed = true
	if a.flushTimer != nil {
		a.flushTimer.Stop()
		a.flushTimer = nil
	}
	a.mu.Unlock()
}

func (a *RateLimitArbiter) RecordSample(downBps, upBps int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if downBps <= 0 && upBps <= 0 {
		return
	}
	now := a.now()
	a.samples = append(a.samples, rateSample{at: now, downBps: max(downBps, 0), upBps: max(upBps, 0)})
	a.pruneSamplesLocked(now)
}

func (a *RateLimitArbiter) pruneSamplesLocked(now time.Time) {
	cutoff := now.Add(-DefaultRateSampleWindow)
	keep := 0
	for _, s := range a.samples {
		if !s.at.Before(cutoff) {
			a.samples[keep] = s
			keep++
		}
	}
	a.samples = a.samples[:keep]
}

// SetUserLimits updates configured positive caps (nil or <=0 means unlimited)
// and immediately re-evaluates the target budget.
func (a *RateLimitArbiter) SetUserLimits(downCapBps, upCapBps *int64) RateLimitTarget {
	a.mu.Lock()
	a.userDownCap = normalizeCapPtr(downCapBps)
	a.userUpCap = normalizeCapPtr(upCapBps)
	target := a.computeLocked()
	fn, shouldApply := a.prepareApplyLocked(target, true)
	a.mu.Unlock()
	if shouldApply {
		a.invokeApply(fn, target)
	}
	return target
}

// SetActiveEngines sets the number of concurrent download engines sharing the budget.
// Updates arriving inside the 1s throttle window are flushed via a trailing timer.
func (a *RateLimitArbiter) SetActiveEngines(count int) RateLimitTarget {
	if count < 1 {
		count = 1
	}
	a.mu.Lock()
	a.activeEngines = count
	target := a.computeLocked()
	fn, shouldApply := a.prepareApplyLocked(target, false)
	a.mu.Unlock()
	if shouldApply {
		a.invokeApply(fn, target)
	}
	return target
}

// AcquirePlaybackLease acquires or transfers the throttling lease to generation gen.
// Generations strictly older than the current lease or already released are ignored.
func (a *RateLimitArbiter) AcquirePlaybackLease(gen uint64) (RateLimitTarget, bool) {
	a.mu.Lock()
	if gen == 0 || gen < a.leaseGen || gen <= a.maxReleasedGen {
		target := a.computeLocked()
		a.mu.Unlock()
		return target, false
	}
	a.leaseGen = gen
	target := a.computeLocked()
	fn, shouldApply := a.prepareApplyLocked(target, true)
	a.mu.Unlock()
	if shouldApply {
		a.invokeApply(fn, target)
	}
	return target, true
}

// ReleasePlaybackLease releases the lease ONLY if gen matches the active lease generation.
// Stale Stop callbacks from earlier episodes never unlock a newer episode's lease,
// and unmatched generations never poison future leases.
func (a *RateLimitArbiter) ReleasePlaybackLease(gen uint64) (RateLimitTarget, bool) {
	a.mu.Lock()
	if gen == 0 || gen != a.leaseGen {
		target := a.computeLocked()
		a.mu.Unlock()
		return target, false
	}
	if gen > a.maxReleasedGen {
		a.maxReleasedGen = gen
	}
	a.leaseGen = 0
	target := a.computeLocked()
	fn, shouldApply := a.prepareApplyLocked(target, true)
	a.mu.Unlock()
	if shouldApply {
		a.invokeApply(fn, target)
	}
	return target, true
}

// CurrentTarget computes the current effective download-scope budget.
func (a *RateLimitArbiter) CurrentTarget() RateLimitTarget {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.computeLocked()
}

func percentOfOverflowSafe(ref int64, pct int64) int64 {
	if ref <= 0 || pct <= 0 {
		return 0
	}
	return (ref/100)*pct + ((ref%100)*pct)/100
}

func (a *RateLimitArbiter) computeLocked() RateLimitTarget {
	if a.leaseGen == 0 {
		// Enforce engine minimum floor even when no playback lease is held.
		if (a.userDownCap != nil && *a.userDownCap < MinActiveBlockBps) ||
			(a.userUpCap != nil && *a.userUpCap < MinActiveBlockBps) {
			return RateLimitTarget{PauseDownload: true}
		}
		return RateLimitTarget{
			DownBps: cloneInt64Ptr(a.userDownCap),
			UpBps:   cloneInt64Ptr(a.userUpCap),
		}
	}

	now := a.now()
	a.pruneSamplesLocked(now)

	downFallback := DefaultDesktopFallbackDownBps
	if a.isAndroid {
		downFallback = DefaultAndroidFallbackDownBps
	}

	downRef, downEst := resolveReference(a.userDownCap, a.samples, func(s rateSample) int64 { return s.downBps }, downFallback)
	upRef, upEst := resolveReference(a.userUpCap, a.samples, func(s rateSample) int64 { return s.upBps }, DefaultFallbackUpBps)

	engines := int64(max(a.activeEngines, 1))
	downBudget := percentOfOverflowSafe(downRef, PlaybackThrottlePercent) / engines
	upBudget := percentOfOverflowSafe(upRef, PlaybackThrottlePercent) / engines

	// Never raise user's configured positive cap.
	if a.userDownCap != nil && downBudget > *a.userDownCap {
		downBudget = *a.userDownCap
	}
	if a.userUpCap != nil && upBudget > *a.userUpCap {
		upBudget = *a.userUpCap
	}

	// Clamp to engine u32::MAX limit.
	if downBudget > MaxEngineRateBps {
		downBudget = MaxEngineRateBps
	}
	if upBudget > MaxEngineRateBps {
		upBudget = MaxEngineRateBps
	}

	// If upload falls below MinActiveBlockBps on an estimated/uncapped default,
	// lift only up to the minimum engine block floor (never exceeding user's explicit cap).
	if upBudget < MinActiveBlockBps && a.userUpCap == nil {
		upBudget = MinActiveBlockBps
	}

	// Never emit 0 or sub-floor values to the engine; pause scheduling instead.
	if downBudget < MinActiveBlockBps || upBudget < MinActiveBlockBps {
		return RateLimitTarget{
			PauseDownload: true,
			Estimated:     downEst || upEst,
		}
	}

	return RateLimitTarget{
		DownBps:       &downBudget,
		UpBps:         &upBudget,
		PauseDownload: false,
		Estimated:     downEst || upEst,
	}
}

func (a *RateLimitArbiter) prepareApplyLocked(target RateLimitTarget, force bool) (func(RateLimitTarget), bool) {
	if a.applyFn == nil || a.closed {
		return nil, false
	}
	if a.hasApplied && sameRateLimitTarget(a.lastApplied, target) {
		return nil, false
	}
	now := a.now()
	if !force && !a.lastApplyAt.IsZero() {
		elapsed := now.Sub(a.lastApplyAt)
		if elapsed < MinRateApplyInterval {
			if a.flushTimer == nil {
				wait := MinRateApplyInterval - elapsed
				a.flushTimer = time.AfterFunc(wait, a.flushDeferred)
			}
			return nil, false
		}
	}
	if a.flushTimer != nil {
		a.flushTimer.Stop()
		a.flushTimer = nil
	}
	a.lastApplied = cloneTarget(target)
	a.lastApplyAt = now
	a.hasApplied = true
	return a.applyFn, true
}

func (a *RateLimitArbiter) flushDeferred() {
	a.mu.Lock()
	a.flushTimer = nil
	if a.closed || a.applyFn == nil {
		a.mu.Unlock()
		return
	}
	target := a.computeLocked()
	fn, shouldApply := a.prepareApplyLocked(target, true)
	a.mu.Unlock()
	if shouldApply {
		a.invokeApply(fn, target)
	}
}

func (a *RateLimitArbiter) invokeApply(fn func(RateLimitTarget), target RateLimitTarget) {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	fn(cloneTarget(target))
}

func resolveReference(userCap *int64, samples []rateSample, pick func(rateSample) int64, fallback int64) (int64, bool) {
	if userCap != nil && *userCap > 0 {
		return *userCap, false
	}
	vals := make([]int64, 0, len(samples))
	for _, s := range samples {
		if v := pick(s); v > 0 {
			vals = append(vals, v)
		}
	}
	if len(vals) > 0 {
		sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
		return vals[len(vals)/2], false
	}
	return fallback, true
}

func normalizeCapPtr(p *int64) *int64 {
	if p == nil || *p <= 0 {
		return nil
	}
	v := *p
	if v > MaxEngineRateBps {
		v = MaxEngineRateBps
	}
	return &v
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTarget(t RateLimitTarget) RateLimitTarget {
	return RateLimitTarget{
		DownBps:       cloneInt64Ptr(t.DownBps),
		UpBps:         cloneInt64Ptr(t.UpBps),
		PauseDownload: t.PauseDownload,
		Estimated:     t.Estimated,
	}
}

func sameRateLimitTarget(a, b RateLimitTarget) bool {
	eqPtr := func(x, y *int64) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		return *x == *y
	}
	return a.PauseDownload == b.PauseDownload &&
		a.Estimated == b.Estimated &&
		eqPtr(a.DownBps, b.DownBps) &&
		eqPtr(a.UpBps, b.UpBps)
}
