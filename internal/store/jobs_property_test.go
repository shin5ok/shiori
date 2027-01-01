package store

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

type quotaSM struct {
	q             quota
	now           time.Time
	minuteGranted map[time.Time]int
	dayGranted    map[string]int
	monotonic     bool
}

func newQuotaSM(monotonic bool) *quotaSM {
	return &quotaSM{
		now:           time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC),
		minuteGranted: map[time.Time]int{},
		dayGranted:    map[string]int{},
		monotonic:     monotonic,
	}
}

func (sm *quotaSM) Consume(t *rapid.T) {
	ok := consumeQuota(&sm.q, sm.now)
	if ok && sm.monotonic {
		m := sm.now.Truncate(time.Minute)
		d := sm.now.Format("2006-01-02")
		sm.minuteGranted[m]++
		sm.dayGranted[d]++
	}
}

func (sm *quotaSM) AdvanceSeconds(t *rapid.T) {
	sec := rapid.IntRange(0, 120).Draw(t, "sec")
	sm.now = sm.now.Add(time.Duration(sec) * time.Second)
}

func (sm *quotaSM) AdvanceHours(t *rapid.T) {
	hr := rapid.IntRange(0, 30).Draw(t, "hr")
	sm.now = sm.now.Add(time.Duration(hr) * time.Hour)
}

func (sm *quotaSM) Check(t *rapid.T) {
	if sm.q.MinuteCount < 0 || sm.q.MinuteCount > 3 {
		t.Fatalf("MinuteCount out of bounds [0,3]: %d", sm.q.MinuteCount)
	}
	if sm.q.DayCount < 0 || sm.q.DayCount > 50 {
		t.Fatalf("DayCount out of bounds [0,50]: %d", sm.q.DayCount)
	}
	if sm.monotonic {
		for m, count := range sm.minuteGranted {
			if count > 3 {
				t.Fatalf("granted %d (>3) requests in minute %s", count, m)
			}
		}
		for d, count := range sm.dayGranted {
			if count > 50 {
				t.Fatalf("granted %d (>50) requests on day %s", count, d)
			}
		}
	}
}

// TestConsumeQuota_MonotonicStateMachine は時刻が単調増加する任意の操作列で
// 分あたり上限 3・日あたり上限 50 を絶対に超えないことを検証する。
func TestConsumeQuota_MonotonicStateMachine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sm := newQuotaSM(true)
		t.Repeat(rapid.StateMachineActions(sm))
	})
}

type skewedQuotaSM struct {
	q   quota
	now time.Time
}

func (sm *skewedQuotaSM) Consume(*rapid.T) {
	consumeQuota(&sm.q, sm.now)
}

func (sm *skewedQuotaSM) JumpClock(t *rapid.T) {
	// 時刻逆行（クロックスキュー）も含めた任意シフト
	sec := rapid.IntRange(-7200, 90000).Draw(t, "shiftSec")
	sm.now = sm.now.Add(time.Duration(sec) * time.Second)
}

func (sm *skewedQuotaSM) Check(t *rapid.T) {
	if sm.q.MinuteCount < 0 || sm.q.MinuteCount > 3 {
		t.Fatalf("MinuteCount out of bounds [0,3] under clock skew: %d", sm.q.MinuteCount)
	}
	if sm.q.DayCount < 0 || sm.q.DayCount > 50 {
		t.Fatalf("DayCount out of bounds [0,50] under clock skew: %d", sm.q.DayCount)
	}
}

// TestConsumeQuota_ClockSkewBoundedness は時刻逆行を含む任意の時計ジャンプでも
// カウンタが負数・上限超に壊れないことを検証する。
func TestConsumeQuota_ClockSkewBoundedness(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sm := &skewedQuotaSM{now: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)}
		t.Repeat(rapid.StateMachineActions(sm))
	})
}
