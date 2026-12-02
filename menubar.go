package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"time"

	"fyne.io/systray"
)

func runMenubar() {
	systray.Run(menubarReady, func() {})
}

func menubarReady() {
	systray.SetTitle("USB …")
	systray.SetTooltip("USB tether")

	mState := systray.AddMenuItem("Starting…", "")
	mState.Disable()
	mTraffic := systray.AddMenuItem("", "")
	mTraffic.Disable()
	mTraffic.Hide()
	systray.AddSeparator()
	mPause := systray.AddMenuItem("Pause (use Wi-Fi)", "Stop routing through the phone")
	mRestart := systray.AddMenuItem("Reconnect", "Restart the tunnel")
	mDash := systray.AddMenuItem("Open dashboard", "Live connections and traffic")
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("Hide menu bar icon", "The tether keeps running")

	client := http.Client{Timeout: 2 * time.Second}
	post := func(path string) {
		resp, err := client.Post("http://"+statusAddr+path, "text/plain", nil)
		if err == nil {
			resp.Body.Close()
		}
	}

	paused := false
	go func() {
		for {
			select {
			case <-mPause.ClickedCh:
				if paused {
					post("/resume")
				} else {
					post("/pause")
				}
			case <-mRestart.ClickedCh:
				post("/restart")
			case <-mDash.ClickedCh:
				_ = exec.Command("open", "http://"+clashAddr+"/ui/").Run()
			case <-mQuit.ClickedCh:
				systray.Quit()
				return
			}
		}
	}()

	for {
		var st Status
		resp, err := client.Get("http://" + statusAddr + "/status")
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&st)
			resp.Body.Close()
		}
		if err != nil {
			st = Status{State: "error", Message: "Tether service not running"}
		}

		paused = st.State == "paused"
		if paused {
			mPause.SetTitle("Resume USB tether")
		} else {
			mPause.SetTitle("Pause (use Wi-Fi)")
		}
		mState.SetTitle(st.Message)

		switch st.State {
		case "connected":
			systray.SetTitle("📱 ↓" + rate(st.DownRate))
			mTraffic.SetTitle(fmt.Sprintf("↓ %s/s  ↑ %s/s  ·  %s down, %s up  ·  %d conns",
				size(st.DownRate), size(st.UpRate), size(st.DownTotal), size(st.UpTotal), st.Connections))
			mTraffic.Show()
			mDash.Enable()
		case "starting":
			systray.SetTitle("📱 …")
			mTraffic.Hide()
			mDash.Disable()
		case "paused":
			systray.SetTitle("📱 ‖")
			mTraffic.Hide()
			mDash.Disable()
		case "error", "unauthorized", "tethering_mode":
			systray.SetTitle("📱 !")
			mTraffic.Hide()
			mDash.Disable()
		default: // waiting
			systray.SetTitle("📱 –")
			mTraffic.Hide()
			mDash.Disable()
		}
		time.Sleep(time.Second)
	}
}

// rate is a compact speed for the menu bar title, e.g. "1.2M".
func rate(bps int64) string {
	switch {
	case bps >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(bps)/(1<<20))
	case bps >= 1<<10:
		return fmt.Sprintf("%dK", bps>>10)
	default:
		return fmt.Sprintf("%dB", bps)
	}
}

func size(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
