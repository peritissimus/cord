package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A handset is one phone. adb lists it once for each connection, so the same
// phone on a cable and on Wi-Fi is two devices there and one here.
type handset struct {
	ID     string // hardware serial, the same on every connection
	Serial string // what adb -s takes. On Wi-Fi an address whose port changes
	Name   string // maker and model

	Key     string // from the phone book
	Default bool
	asked   bool // the phone itself told us its serial and name
}

func (h handset) String() string {
	link := "cable"
	if wireless(h.Serial) {
		link = "Wi-Fi " + h.Serial
	}
	if h.Key == "" {
		return fmt.Sprintf("%s (%s, %s)", h.ID, h.Name, link)
	}
	if h.Default {
		link += ", default"
	}
	return fmt.Sprintf("%s (%s, serial %s, %s)", h.Key, h.Name, h.ID, link)
}

// wireless reports a network connection: host:port, or a name found by mDNS.
func wireless(serial string) bool {
	return strings.Contains(serial, ":") || strings.Contains(serial, "._adb")
}

// handsets caches what a connection told us about its phone.
type handsets struct {
	mu   sync.Mutex
	seen map[string]handset
}

// identify asks a phone for its hardware serial and name, once for each
// connection. A phone that does not answer keeps its adb name.
func (a *ADB) identify(ctx context.Context, d device) handset {
	key := d.Serial + "\x00" + d.Transport
	a.known.mu.Lock()
	h, ok := a.known.seen[key]
	a.known.mu.Unlock()
	if ok {
		return h
	}
	h = handset{ID: d.Serial, Serial: d.Serial, Name: d.Model}
	out, err := a.run(ctx, 4*time.Second, "-s", d.Serial, "shell",
		"getprop ro.serialno; getprop ro.product.manufacturer; getprop ro.product.model")
	f := strings.Split(out, "\n")
	if err != nil || len(f) != 3 || strings.TrimSpace(f[0]) == "" {
		return h
	}
	h.asked = true
	h.ID, h.Name = strings.TrimSpace(f[0]), strings.TrimSpace(f[1])+" "+strings.TrimSpace(f[2])
	a.known.mu.Lock()
	defer a.known.mu.Unlock()
	if a.known.seen == nil {
		a.known.seen = make(map[string]handset)
	}
	a.known.seen[key] = h
	return h
}

// handsets lists the phones that are ready, preferring the cable for one that
// is connected twice, and describes the devices that are not ready.
func (a *ADB) handsets(ctx context.Context) (ready []handset, other []string, err error) {
	devs, err := a.devices(ctx)
	if err != nil {
		return nil, nil, err
	}
	found := make([]handset, len(devs))
	var wg sync.WaitGroup
	for i, d := range devs {
		if d.State != "device" {
			other = append(other, d.Serial+" ("+d.State+")")
			continue
		}
		wg.Go(func() { found[i] = a.identify(ctx, d) })
	}
	wg.Wait()
	at := make(map[string]int)
	for _, h := range found {
		if h.Serial == "" {
			continue
		}
		i, dup := at[h.ID]
		if !dup {
			at[h.ID] = len(ready)
			ready = append(ready, h)
		} else if wireless(ready[i].Serial) && !wireless(h.Serial) {
			ready[i] = h
		}
	}
	return ready, other, a.enroll(ctx, ready)
}

// squash makes SM-M315F, SM_M315F and "sm m315f" the same.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func describe(phones []handset, other []string) string {
	var s []string
	for _, h := range phones {
		s = append(s, h.String())
	}
	return strings.Join(append(s, other...), ", ")
}

// resolve picks the phone to act on: the one asked for, or else the default.
// If that phone is not ready it never settles for another.
func (a *ADB) resolve(ctx context.Context, want string) (handset, error) {
	asked := want
	if want == "" {
		def, err := a.defaultSerial()
		if err != nil {
			return handset{}, err
		}
		devs, err := a.devices(ctx)
		if err != nil {
			return handset{}, err
		}
		if len(devs) == 0 {
			return handset{}, errors.New("no phone connected over adb (check the cable, USB debugging, and USB mode: File transfer)")
		}
		// The usual case, the default on a cable, needs no question to the phone.
		for _, d := range devs {
			if def != "" && d.Serial == def && d.State == "device" {
				return handset{ID: def, Serial: def, Name: d.Model}, nil
			}
		}
		want = def
	}
	ready, other, err := a.handsets(ctx)
	if err != nil {
		return handset{}, err
	}
	if want == "" {
		switch {
		case len(ready) == 1:
			return ready[0], nil
		case len(ready) > 1:
			return handset{}, fmt.Errorf("several phones are connected and none is the default. Pass phone, or run cordd phones default KEY: %s", describe(ready, nil))
		case strings.Contains(strings.Join(other, " "), "(unauthorized)"):
			return handset{}, errors.New("phone is connected but not authorised: unlock it and accept the USB debugging prompt")
		}
		return handset{}, fmt.Errorf("no phone is ready: %s", describe(nil, other))
	}
	for _, h := range ready {
		if h.ID == want || h.Serial == want || h.Key != "" && strings.EqualFold(h.Key, want) {
			return h, nil
		}
	}
	if asked == "" {
		return handset{}, fmt.Errorf("the default phone %s is not ready. Connect it, or pass phone to use another. Connected: %s", a.label(want), describe(ready, other))
	}
	// The key of a phone that is away must not match a similar one.
	b, err := a.book()
	if err != nil {
		return handset{}, err
	}
	_, away := b.key(want)
	var hits []handset
	if q := squash(want); q != "" && !away {
		for _, h := range ready {
			if strings.Contains(squash(h.Name), q) || squash(h.ID) == q {
				hits = append(hits, h)
			}
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		if len(ready)+len(other) == 0 {
			return handset{}, fmt.Errorf("phone %q is not connected, and no other phone is", want)
		}
		return handset{}, fmt.Errorf("phone %q is not ready. Connected: %s", want, describe(ready, other))
	}
	return handset{}, fmt.Errorf("%q matches several phones, use a key: %s", want, describe(hits, nil))
}

// phoneInput is the target of tools that act on a phone but not on a display.
type phoneInput struct {
	Phone string `json:"phone,omitempty" jsonschema:"which phone, by key from list_phones. Omit for the default phone"`
}

func (in phoneInput) phoneName() string { return strings.TrimSpace(in.Phone) }

// on returns a copy aimed at one phone. The shared default never changes.
func (p *phone) on(in phoneInput) *phone {
	target := *p
	target.want = in.phoneName()
	return &target
}

// handset resolves the phone for this call, or returns the one already bound.
func (p *phone) handset(ctx context.Context) (handset, error) {
	if p.owner != nil && !p.owner.alive() {
		return handset{}, errors.New("background display closed")
	}
	if p.boundSerial != "" {
		return handset{ID: p.id(), Serial: p.boundSerial}, nil
	}
	return p.adb.resolve(ctx, p.want)
}

func (p *phone) id() string {
	if p.phoneID != "" {
		return p.phoneID
	}
	return p.boundSerial
}

// lock is a phoneLock for this phone only, so that phones don't wait for
// each other.
func (p *phone) lock(ctx context.Context, operation string) (*os.File, error) {
	h, err := p.handset(ctx)
	if err != nil {
		return nil, err
	}
	return phoneLock(ctx, fmt.Sprintf("%s-%x", operation, sha256.Sum256([]byte(h.ID)))[:len(operation)+13])
}

// mainScreen is the lock for the main display of one phone.
func (s *sessionPool) mainScreen(id string) *sync.RWMutex {
	s.mainMu.Lock()
	defer s.mainMu.Unlock()
	if s.mainBusy[id] == nil {
		if s.mainBusy == nil {
			s.mainBusy = make(map[string]*sync.RWMutex)
		}
		s.mainBusy[id] = new(sync.RWMutex)
	}
	return s.mainBusy[id]
}

func (p *phone) listPhones(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	list, err := p.adb.phoneList(ctx)
	if err != nil {
		return nil, nil, err
	}
	return text(list), nil, nil
}

// tetherPhone picks the phone for the Mac's internet. Only a cable will do: a
// phone on Wi-Fi goes away with the network it should replace. The
// default phone is the only choice if there is one, as each phone has its own
// data plan. Otherwise keep to the one used last.
func tetherPhone(devs []device, chosen, last string) (ready *device, unauthorized bool) {
	for i, d := range devs {
		if wireless(d.Serial) || chosen != "" && d.Serial != chosen {
			continue
		}
		switch d.State {
		case "device":
			if ready == nil || d.Serial == last {
				ready = &devs[i]
			}
		case "unauthorized":
			unauthorized = true
		}
	}
	return ready, unauthorized
}
