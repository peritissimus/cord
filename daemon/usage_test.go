package main

import (
	"strings"
	"testing"
	"time"
)

func cappedUsage(now time.Time) Usage {
	u := defaultUsage(now)
	on := true
	_ = u.apply(UsagePlan{Period: "monthly", ResetDay: 1, CapBytes: 1000, CutOff: &on}, now)
	return u
}

func TestCutOffAtCap(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	u := cappedUsage(now)
	u.add(999, now)
	if u.capped(now) {
		t.Fatal("capped below the allowance")
	}
	u.add(1, now)
	if !u.capped(now) {
		t.Fatal("not capped at the allowance")
	}
	w := warnings(nil, &u, now)
	if len(w) != 1 || w[0].Code != "cap_reached" || !strings.Contains(w[0].Message, "off until") {
		t.Fatalf("warning = %+v", w)
	}

	off := false
	_ = u.apply(UsagePlan{Period: "monthly", ResetDay: 1, CapBytes: 1000, CutOff: &off}, now)
	if u.capped(now) {
		t.Fatal("capped with the cut-off turned off")
	}
	// A script that does not send cut_off keeps the setting.
	_ = u.apply(UsagePlan{Period: "monthly", ResetDay: 1, CapBytes: 1000}, now)
	if u.CutOff {
		t.Fatal("omitted cut_off changed the setting")
	}
}

func TestCutOffOverride(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	u := cappedUsage(now)
	u.add(5000, now)

	if err := u.override(UsageOverride{Hours: 1}, now); err != nil {
		t.Fatal(err)
	}
	if u.capped(now.Add(59*time.Minute)) || !u.overriding(now.Add(59*time.Minute)) {
		t.Fatal("override for 1 hour did not let traffic run")
	}
	if !u.capped(now.Add(61 * time.Minute)) {
		t.Fatal("cut-off did not come back after the hour")
	}

	if err := u.override(UsageOverride{RestOfPeriod: true}, now); err != nil {
		t.Fatal(err)
	}
	if u.capped(u.CycleEnd.Add(-time.Second)) {
		t.Fatal("rest-of-period override ended early")
	}
	_ = u.override(UsageOverride{Cancel: true}, now)
	if !u.capped(now) {
		t.Fatal("cancel did not stop traffic again")
	}
	if u.override(UsageOverride{}, now) == nil {
		t.Fatal("empty override accepted")
	}

	// Hours past the reset stop at the reset.
	_ = u.override(UsageOverride{Hours: 24 * 60}, now)
	if !u.OverrideUntil.Equal(u.CycleEnd) {
		t.Fatalf("override until %v, want cycle end %v", u.OverrideUntil, u.CycleEnd)
	}
}

func TestCutOffLiftsAtReset(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.Local)
	u := cappedUsage(now)
	u.add(5000, now)
	_ = u.override(UsageOverride{Hours: 1}, now)
	next := time.Date(2027, 1, 1, 0, 0, 1, 0, time.Local)
	u.roll(next)
	if u.capped(next) || u.UsedBytes != 0 || u.OverrideUntil != nil || !u.CutOff {
		t.Fatalf("new cycle: capped=%v used=%d override=%v cutoff=%v", u.capped(next), u.UsedBytes, u.OverrideUntil, u.CutOff)
	}
}
