package xfrcore

import (
	"math"
	"sync"
	"time"
)

const (
	defaultRateWindow    = 2 * time.Second
	defaultRateColdStart = 500 * time.Millisecond
	rateBucketCount      = 16
	defaultRateBucketDur = defaultRateWindow / rateBucketCount
)

type rateBucket struct {
	slot  int64
	bytes uint64
	valid bool
}

// RateTracker estimates transfer throughput with a 2-second, 16-bucket sliding window
// and falls back to cumulative average during the initial 500ms cold-start period.
type RateTracker struct {
	mu         sync.Mutex
	window     time.Duration
	coldStart  time.Duration
	bucketDur  time.Duration
	startedAt  time.Time
	started    bool
	totalBytes uint64
	buckets    [rateBucketCount]rateBucket
}

func NewRateTracker(startedAt time.Time) *RateTracker {
	return &RateTracker{
		window:    defaultRateWindow,
		coldStart: defaultRateColdStart,
		bucketDur: defaultRateBucketDur,
		startedAt: startedAt,
		started:   !startedAt.IsZero(),
	}
}

func (t *RateTracker) Add(now time.Time, deltaBytes uint64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.addLocked(now, deltaBytes)
}

func (t *RateTracker) Rate(now time.Time) uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rateLocked(now)
}

func (t *RateTracker) Record(now time.Time, deltaBytes uint64) uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.addLocked(now, deltaBytes)
	return t.rateLocked(now)
}

func (t *RateTracker) addLocked(now time.Time, deltaBytes uint64) {
	if !t.started {
		if now.IsZero() {
			return
		}
		t.startedAt = now
		t.started = true
	}
	if deltaBytes == 0 {
		return
	}
	t.totalBytes = saturatingAddUint64(t.totalBytes, deltaBytes)
	elapsed := max(now.Sub(t.startedAt), 0)
	slot := int64(elapsed / t.bucketDur)
	idx := slot % rateBucketCount
	b := &t.buckets[idx]
	if b.valid && b.slot == slot {
		b.bytes = saturatingAddUint64(b.bytes, deltaBytes)
		return
	}
	if b.valid && b.slot > slot {
		return
	}
	*b = rateBucket{slot: slot, bytes: deltaBytes, valid: true}
}

func (t *RateTracker) rateLocked(now time.Time) uint64 {
	if !t.started || now.IsZero() {
		return 0
	}
	elapsed := now.Sub(t.startedAt)
	if elapsed <= 0 {
		return 0
	}
	if elapsed < t.coldStart {
		return calcBytesPerSec(t.totalBytes, elapsed)
	}
	curSlot := int64(elapsed / t.bucketDur)
	oldestSlot := max(curSlot-int64(rateBucketCount-1), 0)
	var windowBytes uint64
	for i := range t.buckets {
		b := t.buckets[i]
		if b.valid && b.slot >= oldestSlot && b.slot <= curSlot {
			windowBytes = saturatingAddUint64(windowBytes, b.bytes)
		}
	}
	span := elapsed - time.Duration(oldestSlot)*t.bucketDur
	if span <= 0 {
		return 0
	}
	return calcBytesPerSec(windowBytes, span)
}

func calcBytesPerSec(bytes uint64, elapsed time.Duration) uint64 {
	if bytes == 0 || elapsed <= 0 {
		return 0
	}
	rateF := float64(bytes) / elapsed.Seconds()
	if rateF >= float64(math.MaxUint64) || math.IsInf(rateF, 0) || math.IsNaN(rateF) {
		return math.MaxUint64
	}
	return uint64(rateF)
}

func saturatingAddUint64(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}
