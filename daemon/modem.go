package main

// Modem status: what a 5G hotspot shows on its screen, read from the phone
// over adb (radio, signal, bands, battery, temperature) plus warnings for
// running a phone as an always-on modem.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PhoneInfo is the phone's radio and power state, polled while connected.
type PhoneInfo struct {
	Operator  string     `json:"operator,omitempty"`
	Tech      string     `json:"tech,omitempty"`  // "5G NSA", "5G SA", "5G+", "LTE", "3G", ...
	Bands     []string   `json:"bands,omitempty"` // serving cells, primary first: "B3", "n78"
	Level     int        `json:"level"`           // 0-4 bars, as Android rates the primary cell
	LteRsrp   int        `json:"lte_rsrp,omitempty"`
	LteRsrq   int        `json:"lte_rsrq,omitempty"`
	LteSinr   int        `json:"lte_sinr,omitempty"`
	NrRsrp    int        `json:"nr_rsrp,omitempty"`
	NrSinr    int        `json:"nr_sinr,omitempty"`
	DataOn    bool       `json:"data_on"` // mobile data connected on some SIM
	Roaming   bool       `json:"roaming"`
	Battery   int        `json:"battery"`
	Charging  string     `json:"charging,omitempty"` // charging, full, discharging
	TempC     float64    `json:"temp_c,omitempty"`
	FullSince *time.Time `json:"full_since,omitempty"` // at 100% and plugged in since
	Updated   time.Time  `json:"updated"`
}

// Warning is something the user should act on; the app shows them in order.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	hotC        = 42.0 // battery temperature worth a warning
	tooHotC     = 46.0 // Android starts throttling and may stop charging
	fullTooLong = 3 * 24 * time.Hour
)

// pollPhone reads radio and battery state in one adb round trip.
func pollPhone(ctx context.Context, a *ADB, serial string) (*PhoneInfo, error) {
	// Read each dumpsys fully before printing, so dumpsys never sees a closed
	// pipe; markers split the sections.
	out, err := a.shell(ctx, serial,
		`T=$(dumpsys telephony.registry 2>/dev/null); B=$(dumpsys battery 2>/dev/null);`+
			`echo "$T"; echo "@@BATTERY"; echo "$B"`)
	if err != nil {
		return nil, err
	}
	tel, bat, _ := strings.Cut(out, "@@BATTERY")
	p := parseTelephony(tel)
	parseBattery(bat, p)
	p.Updated = time.Now()
	return p, nil
}

var (
	reDataState = regexp.MustCompile(`mDataConnectionState=(-?\d+)`)
	reDisplay   = regexp.MustCompile(`mTelephonyDisplayInfo=TelephonyDisplayInfo \{network=([A-Z_0-9]+), override=([A-Z_0-9]+)`)
	reOperator  = regexp.MustCompile(`mOperatorAlphaLong=([^,]+)`)
	reChannels  = regexp.MustCompile(`mPhysicalChannelConfigs=\[(.*)\]`)
	reChanNet   = regexp.MustCompile(`mNetworkType=([A-Z_]+)`)
	reChanBand  = regexp.MustCompile(`mBand=(\d+)`)
	reSignal    = regexp.MustCompile(`mSignalStrength=SignalStrength:\{(.*)`)
	reLte       = regexp.MustCompile(`mLte=CellSignalStrengthLte: rssi=-?\d+ rsrp=(-?\d+) rsrq=(-?\d+) rssnr=(-?\d+).*? level=(\d+)`)
	reNr        = regexp.MustCompile(`ssRsrp = (-?\d+) ssRsrq = -?\d+ ssSinr = (-?\d+) level = (\d+)`)
	rePrimary   = regexp.MustCompile(`primary=CellSignalStrength(\w+)`)
	reRoamingPS = regexp.MustCompile(`domain=PS transportType=WWAN registrationState=\w+ roamingType=(\w+)`)
	reBattery   = regexp.MustCompile(`(?m)^\s*(level|status|temperature): (-?\d+)`)
	unavailable = 2147483647 // CellInfo.UNAVAILABLE
)

// parseTelephony picks the SIM slot that carries mobile data (dual-SIM phones
// list both, and the idle slot is often first) and reads its radio state.
func parseTelephony(out string) *PhoneInfo {
	blocks := strings.Split(out, "Phone Id=")
	best, bestScore := "", -1
	for _, b := range blocks[1:] {
		score := 0
		if m := reDataState.FindStringSubmatch(b); m != nil && m[1] == "2" { // DATA_CONNECTED
			score = 2
		} else if strings.Contains(b, "mDataRegState=0(IN_SERVICE)") {
			score = 1
		}
		if score > bestScore {
			best, bestScore = b, score
		}
	}
	p := &PhoneInfo{DataOn: bestScore == 2}
	if best == "" {
		return p
	}
	if m := reOperator.FindStringSubmatch(best); m != nil && m[1] != "null" {
		p.Operator = m[1]
	}
	if m := reDisplay.FindStringSubmatch(best); m != nil {
		p.Tech = techName(m[1], m[2])
	}
	if m := reChannels.FindStringSubmatch(best); m != nil {
		for _, cfg := range strings.Split(m[1], "},") {
			net, band := reChanNet.FindStringSubmatch(cfg), reChanBand.FindStringSubmatch(cfg)
			if net == nil || band == nil || band[1] == "0" {
				continue
			}
			prefix := "B"
			if net[1] == "NR" {
				prefix = "n"
			}
			p.Bands = append(p.Bands, prefix+band[1])
		}
	}
	if m := reSignal.FindStringSubmatch(best); m != nil {
		sig := m[1]
		primary := ""
		if pm := rePrimary.FindStringSubmatch(sig); pm != nil {
			primary = pm[1]
		}
		if lm := reLte.FindStringSubmatch(sig); lm != nil {
			p.LteRsrp, p.LteRsrq, p.LteSinr = atoiOK(lm[1]), atoiOK(lm[2]), atoiOK(lm[3])
			if primary == "Lte" {
				p.Level = atoiOK(lm[4])
			}
		}
		if nm := reNr.FindStringSubmatch(sig); nm != nil {
			p.NrRsrp, p.NrSinr = atoiOK(nm[1]), atoiOK(nm[2])
			if primary == "Nr" {
				p.Level = atoiOK(nm[3])
			}
		}
	}
	if m := reRoamingPS.FindStringSubmatch(best); m != nil {
		p.Roaming = m[1] != "NOT_ROAMING"
	}
	return p
}

// techName turns TelephonyDisplayInfo into what a phone's status bar shows.
func techName(network, override string) string {
	switch override {
	case "NR_NSA", "NR_NSA_MMWAVE":
		return "5G NSA"
	case "NR_ADVANCED":
		return "5G+"
	case "LTE_CA":
		return "LTE+"
	case "LTE_ADVANCED_PRO":
		return "LTE-A Pro"
	}
	switch network {
	case "NR":
		return "5G SA"
	case "LTE", "LTE_CA":
		return "LTE"
	case "HSPAP", "HSPA", "HSDPA", "HSUPA", "UMTS", "TD_SCDMA":
		return "3G"
	case "EDGE", "GPRS", "GSM":
		return "2G"
	case "UNKNOWN", "":
		return ""
	}
	return network
}

func parseBattery(out string, p *PhoneInfo) {
	for _, m := range reBattery.FindAllStringSubmatch(out, -1) {
		v := atoiOK(m[2])
		switch m[1] {
		case "level":
			p.Battery = v
		case "status":
			switch v { // BatteryManager.BATTERY_STATUS_*
			case 2:
				p.Charging = "charging"
			case 5:
				p.Charging = "full"
			default:
				p.Charging = "discharging"
			}
		case "temperature":
			p.TempC = float64(v) / 10
		}
	}
}

// atoiOK parses a signal value, mapping Android's "unavailable" to 0.
func atoiOK(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n == unavailable || n == -unavailable {
		return 0
	}
	return n
}

// warnings derives what needs the user's attention, most urgent first.
func warnings(p *PhoneInfo, u *Usage, now time.Time) []Warning {
	var w []Warning
	if p != nil && !p.Updated.IsZero() {
		switch {
		case !p.DataOn:
			w = append(w, Warning{"no_data", "Mobile data is off or there's no signal: nothing will load"})
		case p.Roaming:
			w = append(w, Warning{"roaming", "Phone is roaming: data may cost extra"})
		}
		switch {
		case p.TempC >= tooHotC:
			w = append(w, Warning{"too_hot", fmt.Sprintf("Phone battery is %.0f°C: move it somewhere cooler, out of its case", p.TempC)})
		case p.TempC >= hotC:
			w = append(w, Warning{"hot", fmt.Sprintf("Phone battery is warm (%.0f°C)", p.TempC)})
		}
		if p.FullSince != nil && now.Sub(*p.FullSince) >= fullTooLong {
			w = append(w, Warning{"battery_full", "Phone has been at 100% on the cable for days: turn on its charge limit or optimised charging to protect the battery"})
		}
	}
	if u != nil && u.CapBytes > 0 {
		pct := float64(u.UsedBytes) / float64(u.CapBytes) * 100
		switch {
		case pct >= 100:
			msg := fmt.Sprintf("Data plan used up (%s of %s)", humanBytes(u.UsedBytes), humanBytes(u.CapBytes))
			switch {
			case u.capped(now):
				msg += ": phone data is off until the plan resets " + u.CycleEnd.Format("2 Jan 15:04")
			case u.overriding(now):
				msg += ": running past it until " + u.OverrideUntil.Format("2 Jan 15:04")
			}
			w = append(w, Warning{"cap_reached", msg})
		case pct >= 80:
			w = append(w, Warning{"cap_near", fmt.Sprintf("%.0f%% of the data plan used", pct)})
		}
	}
	return w
}

func humanBytes(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 100e6:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%d KB", n/1000)
}
