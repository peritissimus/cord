package main

// cordd bench: measure each part of the path so tuning has numbers.
//
//   USB link     adb exec-out / adb shell cat, the ceiling the cable allows
//   download/up  HTTP through the tunnel (sockets bound to utun99)
//   latency      HTTP round trip on a warm connection; a bare TCP connect is
//                answered by the Mac-side stack and proves nothing
//   UDP          STUN binding request through the tunnel
//   IPv6         TCP to an IPv6-only host through the tunnel
//   ping         ICMP bound to the tunnel, compared with ping on the phone

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	benchDownURL = "https://speed.cloudflare.com/__down?bytes=%d"
	benchUpURL   = "https://speed.cloudflare.com/__up"
	benchRTTURL  = "https://speed.cloudflare.com/__down?bytes=0"
	benchV6Host  = "ipv6.google.com:443"
	benchSTUN    = "stun.l.google.com:19302"
)

func runBench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	mb := fs.Int("mb", 25, "megabytes per download test (upload uses half); this is mobile data")
	streams := fs.Int("streams", 4, "parallel streams for the multi-stream test")
	skipUSB := fs.Bool("no-usb", false, "skip the USB link test")
	_ = fs.Parse(args)

	ifi, err := net.InterfaceByName(tunName)
	if err != nil {
		return fmt.Errorf("%s not up: is Cord connected? (cordd status)", tunName)
	}
	ctx := context.Background()
	a, err := newADB("")
	if err != nil {
		return err
	}
	serial, err := firstDevice(ctx, a)
	if err != nil {
		return err
	}

	row := func(name, val string) { fmt.Printf("%-22s %s\n", name, val) }
	fail := func(name string, err error) { row(name, "FAIL: "+err.Error()) }

	if !*skipUSB {
		if r, err := usbDown(ctx, a, serial, 100<<20); err != nil {
			fail("USB phone→Mac", err)
		} else {
			row("USB phone→Mac", mbit(r))
		}
		if r, err := usbUp(ctx, a, serial, 50<<20); err != nil {
			fail("USB Mac→phone", err)
		} else {
			row("USB Mac→phone", mbit(r))
		}
	}

	client := tunClient(ifi.Index, 1)
	if rtts, err := httpRTT(client, 7); err != nil {
		fail("latency (HTTP)", err)
	} else {
		row("latency (HTTP)", fmt.Sprintf("%s median, %s min", ms(median(rtts)), ms(rtts[0])))
	}
	if r, err := download(tunClient(ifi.Index, 1), int64(*mb)*1_000_000, 1); err != nil {
		fail("download 1 stream", err)
	} else {
		row("download 1 stream", mbit(r))
	}
	if *streams > 1 {
		if r, err := download(tunClient(ifi.Index, *streams), int64(*mb)*1_000_000, *streams); err != nil {
			fail(fmt.Sprintf("download %d streams", *streams), err)
		} else {
			row(fmt.Sprintf("download %d streams", *streams), mbit(r))
		}
	}
	if r, err := upload(client, int64(*mb)*500_000); err != nil {
		fail("upload 1 stream", err)
	} else {
		row("upload 1 stream", mbit(r))
	}

	if rtt, addr, err := stun(ifi.Index); err != nil {
		fail("UDP (STUN)", err)
	} else {
		row("UDP (STUN)", fmt.Sprintf("ok, %s, public %s", ms(rtt), addr))
	}

	if err := ipv6Reach(ifi.Index); err != nil {
		fail("IPv6", err)
	} else {
		row("IPv6", "ok")
	}

	macPing, macErr := pingMac(tunName)
	phonePing, phoneErr := pingPhone(ctx, a, serial)
	switch {
	case macErr != nil:
		row("ping via tunnel", "no replies (Cord doesn't carry ping; use the phone figure below)")
	case phoneErr == nil && macPing < phonePing/3:
		row("ping via tunnel", ms(macPing)+"  (answered on the Mac, not real)")
	default:
		row("ping via tunnel", ms(macPing))
	}
	if phoneErr != nil {
		fail("ping on phone", phoneErr)
	} else {
		row("ping on phone", ms(phonePing))
	}
	return nil
}

func firstDevice(ctx context.Context, a *ADB) (string, error) {
	devs, err := a.devices(ctx)
	if err != nil {
		return "", err
	}
	chosen, err := a.defaultSerial()
	if err != nil {
		return "", err
	}
	if d, _ := tetherPhone(devs, chosen, ""); d != nil {
		return d.Serial, nil
	}
	return "", errors.New("no phone connected over adb with a USB cable")
}

// The USB tests use an adb forward to a netcat on the phone: the same path
// the tunnel's SOCKS traffic takes. (adb exec-out and adb push run through
// other adb services and give different numbers.)
const benchUSBPort = 18089

// usbDown reads n bytes of zeros from the phone through an adb forward.
func usbDown(ctx context.Context, a *ADB, serial string, n int64) (float64, error) {
	cmd := fmt.Sprintf("dd if=/dev/zero bs=1048576 count=%d 2>/dev/null", n>>20)
	var rate float64
	_, err := usbForward(ctx, a, serial, "nc -l -p %d -s 127.0.0.1 "+cmd, func(c net.Conn) error {
		start := time.Now()
		got, err := io.Copy(io.Discard, c)
		if err != nil {
			return err
		}
		if got != n {
			return fmt.Errorf("got %d of %d bytes", got, n)
		}
		rate = float64(n) / time.Since(start).Seconds()
		return nil
	})
	return rate, err
}

// usbUp writes n random bytes to the phone through an adb forward. The clock
// stops when the phone has counted them all, not when the Mac's socket buffer
// takes them.
func usbUp(ctx context.Context, a *ADB, serial string, n int64) (float64, error) {
	buf := make([]byte, n)
	_, _ = rand.Read(buf) // random, in case anything on the path compresses
	var start time.Time
	out, err := usbForward(ctx, a, serial, fmt.Sprintf(
		// netcat hands the socket to a child as its stdin; the count goes to a
		// file because the child's stdout is the socket.
		"nc -l -p %%d -s 127.0.0.1 sh -c 'head -c %d | wc -c > %[2]s/cordbench'; cat %[2]s/cordbench; rm -f %[2]s/cordbench",
		n, phoneDir), func(c net.Conn) error {
		start = time.Now()
		_, err := c.Write(buf)
		return err
	})
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(out) != strconv.FormatInt(n, 10) {
		return 0, fmt.Errorf("phone counted %q of %d bytes", strings.TrimSpace(out), n)
	}
	return float64(n) / time.Since(start).Seconds(), nil
}

// usbForward starts a one-shot netcat listener on the phone, forwards a local
// port to it, runs f on the connection, closes it and returns what the phone
// command printed.
func usbForward(ctx context.Context, a *ADB, serial, script string, f func(net.Conn) error) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	port := fmt.Sprintf("tcp:%d", benchUSBPort)
	nc := a.cmd(ctx, "-s", serial, "shell", fmt.Sprintf(script, benchUSBPort))
	var out bytes.Buffer
	nc.Stdout = &out
	if err := nc.Start(); err != nil {
		return "", err
	}
	waited := make(chan error, 1)
	go func() { waited <- nc.Wait() }()
	defer func() { _ = nc.Process.Kill() }()
	if _, err := a.run(ctx, 10*time.Second, "-s", serial, "forward", port, port); err != nil {
		return "", err
	}
	defer func() { _, _ = a.run(context.Background(), 5*time.Second, "-s", serial, "forward", "--remove", port) }()

	// adb accepts locally even before the phone listens, so wait until the
	// listening socket shows up in the phone's /proc/net/tcp.
	listening := fmt.Sprintf(":%04X 00000000:0000 0A", benchUSBPort)
	up := false
	for range 25 {
		out, _ := a.shell(ctx, serial, "cat /proc/net/tcp")
		if strings.Contains(out, listening) {
			up = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !up {
		return "", errors.New("netcat on the phone did not start")
	}
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(benchUSBPort))
	if err != nil {
		return "", err
	}
	ferr := f(c)
	c.Close()
	if ferr != nil {
		return "", ferr
	}
	select {
	case <-waited:
	case <-ctx.Done():
		return "", errors.New("phone side did not finish")
	}
	return out.String(), nil
}

// tunClient makes an HTTP client whose sockets are bound to the tunnel, so
// the test measures Cord even when Wi-Fi is also up.
func tunClient(ifIndex, conns int) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second, Control: bindIf(ifIndex)}
	return &http.Client{
		Timeout: 3 * time.Minute,
		Transport: &http.Transport{
			DialContext:         d.DialContext,
			MaxIdleConnsPerHost: conns,
			MaxConnsPerHost:     conns,
			ForceAttemptHTTP2:   false, // one TCP connection per stream
		},
	}
}

func bindIf(ifIndex int) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			if strings.HasSuffix(network, "6") {
				serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IPV6, 125 /* IPV6_BOUND_IF */, ifIndex)
			} else {
				serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_BOUND_IF, ifIndex)
			}
		})
		if err != nil {
			return err
		}
		return serr
	}
}

func httpRTT(c *http.Client, n int) ([]time.Duration, error) {
	get := func() (time.Duration, error) {
		start := time.Now()
		resp, err := c.Get(benchRTTURL)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return time.Since(start), nil
	}
	if _, err := get(); err != nil { // warm up: DNS, TCP, TLS
		return nil, err
	}
	var rtts []time.Duration
	for range n {
		d, err := get()
		if err != nil {
			return nil, err
		}
		rtts = append(rtts, d)
	}
	sort.Slice(rtts, func(i, j int) bool { return rtts[i] < rtts[j] })
	return rtts, nil
}

func download(c *http.Client, per int64, streams int) (float64, error) {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int64
		ferr  error
	)
	start := time.Now()
	for range streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Get(fmt.Sprintf(benchDownURL, per))
			var n int64
			if err == nil {
				n, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err == nil && resp.StatusCode != http.StatusOK {
					err = fmt.Errorf("HTTP %d (speed test server rate limit?)", resp.StatusCode)
				}
			}
			mu.Lock()
			total += n
			if err != nil && ferr == nil {
				ferr = err
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	if ferr != nil {
		return 0, ferr
	}
	return float64(total) / time.Since(start).Seconds(), nil
}

func upload(c *http.Client, n int64) (float64, error) {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	start := time.Now()
	resp, err := c.Post(benchUpURL, "application/octet-stream", bytes.NewReader(buf))
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return float64(n) / time.Since(start).Seconds(), nil
}

// stun sends an RFC 5389 binding request and returns the round trip and the
// public address the server saw.
func stun(ifIndex int) (time.Duration, string, error) {
	d := net.Dialer{Timeout: 5 * time.Second, Control: bindIf(ifIndex)}
	c, err := d.Dial("udp4", benchSTUN)
	if err != nil {
		return 0, "", err
	}
	defer c.Close()
	req := make([]byte, 20)
	binary.BigEndian.PutUint16(req[0:], 0x0001)
	binary.BigEndian.PutUint32(req[4:], 0x2112A442)
	_, _ = rand.Read(req[8:20])
	var best time.Duration
	var addr string
	for range 3 {
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		start := time.Now()
		if _, err := c.Write(req); err != nil {
			return 0, "", err
		}
		buf := make([]byte, 512)
		n, err := c.Read(buf)
		if err != nil {
			return 0, "", fmt.Errorf("no reply: %w", err)
		}
		rtt := time.Since(start)
		if best == 0 || rtt < best {
			best = rtt
		}
		addr = stunMapped(buf[:n])
	}
	return best, addr, nil
}

func stunMapped(b []byte) string {
	for i := 20; i+4 <= len(b); {
		t := binary.BigEndian.Uint16(b[i:])
		l := int(binary.BigEndian.Uint16(b[i+2:]))
		v := b[i+4 : min(i+4+l, len(b))]
		if t == 0x0020 && len(v) >= 8 && v[1] == 1 { // XOR-MAPPED-ADDRESS, IPv4
			port := binary.BigEndian.Uint16(v[2:]) ^ 0x2112
			ip := make(net.IP, 4)
			for k := range 4 {
				ip[k] = v[4+k] ^ []byte{0x21, 0x12, 0xA4, 0x42}[k]
			}
			return fmt.Sprintf("%s:%d", ip, port)
		}
		i += 4 + (l+3)&^3
	}
	return "?"
}

func ipv6Reach(ifIndex int) error {
	d := net.Dialer{Timeout: 5 * time.Second, Control: bindIf(ifIndex)}
	c, err := d.Dial("tcp6", benchV6Host)
	if err != nil {
		return err
	}
	return c.Close()
}

var pingAvg = regexp.MustCompile(`= [\d.]+/([\d.]+)/`)

func parsePing(out []byte) (time.Duration, error) {
	m := pingAvg.FindSubmatch(out)
	if m == nil {
		return 0, errors.New("no replies")
	}
	f, _ := strconv.ParseFloat(string(m[1]), 64)
	return time.Duration(f * float64(time.Millisecond)), nil
}

func pingMac(ifName string) (time.Duration, error) {
	out, _ := exec.Command("/sbin/ping", "-c", "4", "-t", "6", "-b", ifName, "1.1.1.1").CombinedOutput()
	return parsePing(out)
}

func pingPhone(ctx context.Context, a *ADB, serial string) (time.Duration, error) {
	var err error
	for range 2 { // the radio sometimes drops the first burst after a heavy test
		out, _ := a.run(ctx, 15*time.Second, "-s", serial, "shell", "ping -c 4 -W 2 1.1.1.1")
		var d time.Duration
		if d, err = parsePing([]byte(out)); err == nil {
			return d, nil
		}
	}
	return 0, err
}

func median(d []time.Duration) time.Duration { return d[len(d)/2] }

func ms(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond)) }

func mbit(bps float64) string { return fmt.Sprintf("%.0f Mbit/s", bps*8/1e6) }
