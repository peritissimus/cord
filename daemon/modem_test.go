package main

import (
	"reflect"
	"testing"
	"time"
)

// Trimmed from a dual-SIM Realme RMX3241 on Android 13 (identifiers changed):
// slot 0 is empty, slot 1 carries data on LTE B3 with an NR n78 secondary.
const telephonyFixture = `last known state:
  Phone Id=0
    mServiceState={mVoiceRegState=3(POWER_OFF), mDataRegState=3(POWER_OFF), mOperatorAlphaLong=null, mOperatorAlphaShort=null}
    mSignalStrength=SignalStrength:{mLte=CellSignalStrengthLte: rssi=2147483647 rsrp=2147483647 rsrq=2147483647 rssnr=2147483647 cqiTableIndex=2147483647 cqi=2147483647 ta=2147483647 level=0 parametersUseForLevel=0,mNr=CellSignalStrengthNr:{ csiRsrp = 2147483647 csiRsrq = 2147483647 csiCqiTableIndex = 2147483647 csiCqiReport = [] ssRsrp = 2147483647 ssRsrq = 2147483647 ssSinr = 2147483647 level = 0 parametersUseForLevel = 0 },primary=CellSignalStrengthLte}, phoneId=0
    mDataConnectionState=-1
    mTelephonyDisplayInfo=null
    mPhysicalChannelConfigs=[]
  Phone Id=1
    mServiceState={mVoiceRegState=0(IN_SERVICE), mDataRegState=0(IN_SERVICE), mChannelNumber=1301, mOperatorAlphaLong=airtel, mOperatorAlphaShort=airtel, mNetworkRegistrationInfos=[NetworkRegistrationInfo{ domain=PS transportType=WLAN registrationState=NOT_REG_OR_SEARCHING roamingType=NOT_ROAMING accessNetworkTechnology=UNKNOWN}, NetworkRegistrationInfo{ domain=PS transportType=WWAN registrationState=HOME roamingType=NOT_ROAMING accessNetworkTechnology=LTE}]}
    mSignalStrength=SignalStrength:{mLte=CellSignalStrengthLte: rssi=-73 rsrp=-83 rsrq=-10 rssnr=4 cqiTableIndex=2147483647 cqi=2147483647 ta=2147483647 level=4 parametersUseForLevel=0,mNr=CellSignalStrengthNr:{ csiRsrp = 2147483647 csiRsrq = 2147483647 csiCqiTableIndex = 2147483647 csiCqiReport = [] ssRsrp = -80 ssRsrq = -5 ssSinr = 5 level = 3 parametersUseForLevel = 0 },primary=CellSignalStrengthLte}, phoneId=1
    mDataConnectionState=2
    mTelephonyDisplayInfo=TelephonyDisplayInfo {network=LTE, override=NR_NSA, isRoaming=false}
    mPhysicalChannelConfigs=[{mConnectionStatus=PrimaryServing,mCellBandwidthDownlinkKhz=20000,mNetworkType=LTE,mFrequencyRange=MID,mDownlinkChannelNumber=1301,mContextIds=[100, 201],mPhysicalCellId=1,mBand=3}, {mConnectionStatus=SecondaryServing,mCellBandwidthDownlinkKhz=100000,mNetworkType=NR,mFrequencyRange=HIGH,mDownlinkChannelNumber=627936,mContextIds=[100],mPhysicalCellId=2,mBand=78}]
`

func TestParseTelephony(t *testing.T) {
	p := parseTelephony(telephonyFixture)
	want := &PhoneInfo{
		Operator: "airtel", Tech: "5G NSA", Bands: []string{"B3", "n78"}, Level: 4,
		LteRsrp: -83, LteRsrq: -10, LteSinr: 4, NrRsrp: -80, NrSinr: 5, DataOn: true,
	}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("got  %+v\nwant %+v", p, want)
	}
}

func TestParseTelephonyNoData(t *testing.T) {
	p := parseTelephony(`  Phone Id=0
    mServiceState={mVoiceRegState=1(OUT_OF_SERVICE), mDataRegState=1(OUT_OF_SERVICE)}
    mDataConnectionState=0
`)
	if p.DataOn {
		t.Error("DataOn with no connected slot")
	}
	if w := warnings(&PhoneInfo{Updated: time.Now()}, nil, time.Now()); len(w) == 0 || w[0].Code != "no_data" {
		t.Errorf("want no_data warning, got %v", w)
	}
}

func TestParseBattery(t *testing.T) {
	p := &PhoneInfo{}
	parseBattery("Current Battery Service state:\n  AC powered: false\n  USB powered: true\n  status: 5\n  health: 2\n  level: 100\n  temperature: 377\n", p)
	if p.Battery != 100 || p.Charging != "full" || p.TempC != 37.7 {
		t.Errorf("got %+v", p)
	}
}

func TestWarnings(t *testing.T) {
	now := time.Now()
	long := now.Add(-4 * 24 * time.Hour)
	p := &PhoneInfo{DataOn: true, TempC: 47, FullSince: &long, Updated: now}
	u := &Usage{CapBytes: 10e9, UsedBytes: 9e9}
	var codes []string
	for _, w := range warnings(p, u, now) {
		codes = append(codes, w.Code)
	}
	if want := []string{"too_hot", "battery_full", "cap_near"}; !reflect.DeepEqual(codes, want) {
		t.Errorf("codes %v, want %v", codes, want)
	}
}

func TestCycle(t *testing.T) {
	loc := time.FixedZone("IST", 5*3600+1800)
	at := time.Date(2026, 12, 3, 13, 0, 0, 0, loc)
	cases := []struct {
		period     string
		day        int
		start, end time.Time
	}{
		{"monthly", 1, time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2027, 1, 1, 0, 0, 0, 0, loc)},
		{"monthly", 15, time.Date(2026, 11, 15, 0, 0, 0, 0, loc), time.Date(2026, 12, 15, 0, 0, 0, 0, loc)},
		{"daily", 1, time.Date(2026, 12, 3, 0, 0, 0, 0, loc), time.Date(2026, 12, 4, 0, 0, 0, 0, loc)},
	}
	for _, c := range cases {
		s, e := cycle(c.period, c.day, at)
		if !s.Equal(c.start) || !e.Equal(c.end) {
			t.Errorf("%s/%d: got %v–%v", c.period, c.day, s, e)
		}
	}
}

func TestUsageRollsOver(t *testing.T) {
	loc := time.UTC
	u := Usage{Period: "daily", ResetDay: 1}
	day1 := time.Date(2026, 12, 3, 23, 0, 0, 0, loc)
	u.CycleStart, u.CycleEnd = cycle(u.Period, u.ResetDay, day1)
	u.add(500, day1)
	u.add(300, day1.Add(2*time.Hour)) // next day
	if u.UsedBytes != 300 {
		t.Errorf("used %d after rollover, want 300", u.UsedBytes)
	}
	if err := u.apply(UsagePlan{Period: "monthly", ResetDay: 31}, day1); err == nil {
		t.Error("reset_day 31 accepted")
	}
}
