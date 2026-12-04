package main

// Data used per billing cycle, kept across reconnects and reboots, with an
// optional cap. Plans are monthly (resetting on a day of the month) or daily,
// which is common for prepaid plans with a daily allowance.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type Usage struct {
	Period     string    `json:"period"`    // "monthly" or "daily"
	ResetDay   int       `json:"reset_day"` // 1-28, monthly plans
	CapBytes   int64     `json:"cap_bytes"` // 0 = no cap
	UsedBytes  int64     `json:"used_bytes"`
	CycleStart time.Time `json:"cycle_start"`
	CycleEnd   time.Time `json:"cycle_end"`
	// CutOff stops the phone's data when the cap is reached, as a modem's
	// data limit does. OverrideUntil lets it run past the cap until then;
	// a new cycle clears it.
	CutOff        bool       `json:"cut_off"`
	OverrideUntil *time.Time `json:"override_until,omitempty"`
}

// UsagePlan is what the user sets (POST /usage).
type UsagePlan struct {
	Period   string `json:"period"`
	ResetDay int    `json:"reset_day"`
	CapBytes int64  `json:"cap_bytes"`
	Reset    bool   `json:"reset,omitempty"`   // zero the counter now
	CutOff   *bool  `json:"cut_off,omitempty"` // nil keeps the current setting
}

// UsageOverride lets traffic past the cap (POST /usage/override).
type UsageOverride struct {
	Hours        float64 `json:"hours,omitempty"`          // run for this long
	RestOfPeriod bool    `json:"rest_of_period,omitempty"` // run until the cycle resets
	Cancel       bool    `json:"cancel,omitempty"`         // stop again now
}

var usageFile = filepath.Join(varDir, "usage.json")

func defaultUsage(now time.Time) Usage {
	u := Usage{Period: "monthly", ResetDay: 1}
	u.CycleStart, u.CycleEnd = cycle(u.Period, u.ResetDay, now)
	return u
}

func loadUsage(now time.Time) Usage {
	u := defaultUsage(now)
	if b, err := os.ReadFile(usageFile); err == nil {
		var saved Usage
		if json.Unmarshal(b, &saved) == nil && saved.Period != "" {
			u = saved
		}
	}
	u.roll(now)
	return u
}

func (u *Usage) save() error {
	b, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return err
	}
	tmp := usageFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, usageFile)
}

// add counts bytes, starting a new cycle first if the current one has ended.
func (u *Usage) add(n int64, now time.Time) {
	u.roll(now)
	if n > 0 {
		u.UsedBytes += n
	}
}

func (u *Usage) roll(now time.Time) {
	if now.Before(u.CycleEnd) && !now.Before(u.CycleStart) {
		return
	}
	u.CycleStart, u.CycleEnd = cycle(u.Period, u.ResetDay, now)
	u.UsedBytes = 0
	u.OverrideUntil = nil
}

// capped reports whether the cut-off holds the phone's data off now.
func (u *Usage) capped(now time.Time) bool {
	if !u.CutOff || u.CapBytes <= 0 || u.UsedBytes < u.CapBytes {
		return false
	}
	return u.OverrideUntil == nil || !now.Before(*u.OverrideUntil)
}

// overriding reports whether the user let traffic run past a reached cap.
func (u *Usage) overriding(now time.Time) bool {
	return u.CutOff && u.CapBytes > 0 && u.UsedBytes >= u.CapBytes &&
		u.OverrideUntil != nil && now.Before(*u.OverrideUntil)
}

func (u *Usage) override(o UsageOverride, now time.Time) error {
	u.roll(now)
	switch {
	case o.Cancel:
		u.OverrideUntil = nil
	case o.RestOfPeriod:
		t := u.CycleEnd
		u.OverrideUntil = &t
	case o.Hours > 0:
		t := now.Add(time.Duration(o.Hours * float64(time.Hour)))
		if t.After(u.CycleEnd) {
			t = u.CycleEnd
		}
		u.OverrideUntil = &t
	default:
		return errors.New("give hours, rest_of_period or cancel")
	}
	return nil
}

func (u *Usage) apply(p UsagePlan, now time.Time) error {
	switch p.Period {
	case "daily", "monthly":
	default:
		return errors.New(`period must be "daily" or "monthly"`)
	}
	if p.Period == "monthly" && (p.ResetDay < 1 || p.ResetDay > 28) {
		return errors.New("reset_day must be 1-28")
	}
	if p.CapBytes < 0 {
		return errors.New("cap_bytes must be >= 0")
	}
	if p.Period == "daily" {
		p.ResetDay = 1
	}
	changed := p.Period != u.Period || p.ResetDay != u.ResetDay
	u.Period, u.ResetDay, u.CapBytes = p.Period, p.ResetDay, p.CapBytes
	if p.CutOff != nil {
		u.CutOff = *p.CutOff
	}
	if changed {
		// Keep what was used; only the window moves.
		u.CycleStart, u.CycleEnd = cycle(u.Period, u.ResetDay, now)
	}
	if p.Reset {
		u.UsedBytes = 0
	}
	return nil
}

// cycle returns the billing window containing now, in local time.
func cycle(period string, resetDay int, now time.Time) (time.Time, time.Time) {
	y, m, d := now.Date()
	loc := now.Location()
	if period == "daily" {
		start := time.Date(y, m, d, 0, 0, 0, 0, loc)
		return start, start.AddDate(0, 0, 1)
	}
	start := time.Date(y, m, resetDay, 0, 0, 0, 0, loc)
	if d < resetDay {
		start = start.AddDate(0, -1, 0)
	}
	return start, start.AddDate(0, 1, 0)
}
