package main

import (
	"strings"
	"testing"
	"time"
)

func TestLinkTrafficCountsAsOK(t *testing.T) {
	var h linkHealth
	h.reset()
	now := time.Unix(1000, 0)
	if p := h.plan(now, 0); !p.probe {
		t.Fatalf("idle link should be probed, got %+v", p)
	}
	h.lastProbe = now
	h.markFail(now)
	if p := h.plan(now.Add(time.Second), 5000); p.probe || p.act {
		t.Fatalf("bytes from the phone should count as a pass, got %+v", p)
	}
	if h.fails != 0 || !h.pub.OK {
		t.Fatalf("fails=%d ok=%v after traffic", h.fails, h.pub.OK)
	}
}

func TestLinkStallEscalatesWithBackoff(t *testing.T) {
	var h linkHealth
	h.reset()
	now := time.Unix(1000, 0)
	for i := 0; i < stallAfter; i++ {
		if p := h.plan(now, 0); !p.probe {
			t.Fatalf("probe %d not due: %+v", i, p)
		}
		h.lastProbe = now
		h.markFail(now)
		now = now.Add(probeEveryFail)
	}
	if !h.pub.Stalled || len(h.warnings()) != 1 {
		t.Fatalf("not reported stalled after %d failures", stallAfter)
	}
	p := h.plan(now, 0)
	if !p.act || p.stage != 0 {
		t.Fatalf("first action should be stage 0, got %+v", p)
	}
	h.acted(now, "reconnected mobile data")
	if p := h.plan(now.Add(30*time.Second), 0); p.act {
		t.Fatalf("acted again before the wait: %+v", p)
	}
	now = now.Add(recoveryWait[0])
	if p := h.plan(now, 0); !p.act || p.stage != 1 {
		t.Fatalf("second action should be stage 1 after the wait, got %+v", p)
	}
	for i := 1; i < 10; i++ {
		h.acted(now, "x")
	}
	if got := h.nextTry.Sub(now); got != recoveryWait[len(recoveryWait)-1] {
		t.Fatalf("backoff should cap at %s, got %s", recoveryWait[len(recoveryWait)-1], got)
	}
	h.markOK(now)
	if h.pub.Stalled || h.attempt != 0 || h.warnings() != nil {
		t.Fatal("a passing probe should end the outage")
	}
	if h.pub.Recoveries != 10 {
		t.Fatalf("recoveries=%d", h.pub.Recoveries)
	}
}

func TestRecoveryScriptRespectsUserChoice(t *testing.T) {
	for stage := 0; stage < 3; stage++ {
		s, _ := recoveryScript(stage)
		guard := strings.Index(s, "mobile_data")
		change := strings.Index(s, "svc data disable")
		if change < 0 {
			change = strings.Index(s, "airplane-mode enable")
		}
		if guard < 0 || change < 0 || guard > change {
			t.Fatalf("stage %d: settings guard must run before any change: %q", stage, s)
		}
	}
}
