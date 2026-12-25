package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The phone book gives every phone a short key that never changes, and names
// the default: the phone that tools, Mirror and the Mac's internet use unless
// told otherwise. The user's processes write it. The root daemon only reads.
type phoneBook struct {
	Default string       `json:"default"`
	Phones  []knownPhone `json:"phones"`
}

type knownPhone struct {
	Key    string `json:"key"`
	Serial string `json:"serial"` // hardware serial
	Name   string `json:"name"`
}

func (b phoneBook) serial(serial string) (knownPhone, bool) {
	i := slices.IndexFunc(b.Phones, func(k knownPhone) bool { return k.Serial == serial })
	if i < 0 {
		return knownPhone{}, false
	}
	return b.Phones[i], true
}

func (b phoneBook) key(key string) (knownPhone, bool) {
	i := slices.IndexFunc(b.Phones, func(k knownPhone) bool { return strings.EqualFold(k.Key, key) })
	if i < 0 || key == "" {
		return knownPhone{}, false
	}
	return b.Phones[i], true
}

// add keys a phone by its maker: samsung, then samsung-2.
func (b *phoneBook) add(h handset) {
	maker, _, _ := strings.Cut(h.Name, " ")
	base := squash(maker)
	if base == "" {
		base = "phone"
	}
	key := base
	for n := 2; ; n++ {
		if _, taken := b.key(key); !taken {
			break
		}
		key = fmt.Sprintf("%s-%d", base, n)
	}
	b.Phones = append(b.Phones, knownPhone{Key: key, Serial: h.ID, Name: h.Name})
}

// book reads the phone book. A damaged file is an error: starting over would
// forget the default and act on another phone.
func (a *ADB) book() (b phoneBook, err error) {
	if a == nil || a.bookPath == "" {
		return b, nil
	}
	data, err := os.ReadFile(a.bookPath)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &b)
	}
	if err != nil {
		return phoneBook{}, fmt.Errorf("read the phone list %s: %w", a.bookPath, err)
	}
	return b, nil
}

func (a *ADB) editBook(ctx context.Context, edit func(*phoneBook) error) (phoneBook, error) {
	lock, err := phoneLock(ctx, "phones")
	if err != nil {
		return phoneBook{}, err
	}
	defer lock.Close()
	b, err := a.book()
	if err != nil {
		return b, err
	}
	if err = edit(&b); err != nil {
		return b, err
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return b, err
	}
	if err = os.MkdirAll(filepath.Dir(a.bookPath), 0o755); err != nil {
		return b, err
	}
	tmp := a.bookPath + ".tmp"
	if err = os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return b, err
	}
	return b, os.Rename(tmp, a.bookPath)
}

// enroll adds new phones to the book and fills in their keys. The first phone
// that is connected alone becomes the default.
func (a *ADB) enroll(ctx context.Context, ready []handset) error {
	if a.bookPath == "" {
		return nil
	}
	b, err := a.book()
	if err != nil {
		return err
	}
	missing := func(b phoneBook) bool {
		return slices.ContainsFunc(ready, func(h handset) bool {
			_, known := b.serial(h.ID)
			return h.asked && (!known || b.Default == "" && len(ready) == 1)
		})
	}
	if missing(b) {
		if b, err = a.editBook(ctx, func(b *phoneBook) error {
			for _, h := range ready {
				if _, known := b.serial(h.ID); h.asked && !known {
					b.add(h)
				}
			}
			if k, ok := b.serial(ready[0].ID); ok && b.Default == "" && len(ready) == 1 {
				b.Default = k.Key
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for i := range ready {
		if k, ok := b.serial(ready[i].ID); ok {
			ready[i].Key, ready[i].Default = k.Key, k.Key == b.Default
		}
	}
	return nil
}

// label is what people and agents call a phone: its key, if it has one.
func (a *ADB) label(id string) string {
	if b, err := a.book(); err == nil {
		if k, ok := b.serial(id); ok {
			return k.Key
		}
	}
	return id
}

// defaultSerial is empty until there is a default.
func (a *ADB) defaultSerial() (string, error) {
	b, err := a.book()
	k, _ := b.key(b.Default)
	return k.Serial, err
}

// phoneList describes the connected phones, and the default if it is away.
func (a *ADB) phoneList(ctx context.Context) (string, error) {
	ready, other, err := a.handsets(ctx)
	if err != nil {
		return "", err
	}
	var s strings.Builder
	fmt.Fprintf(&s, "%d ready\n", len(ready))
	for _, h := range ready {
		fmt.Fprintln(&s, h)
	}
	for _, o := range other {
		fmt.Fprintln(&s, "not ready: "+o)
	}
	b, err := a.book()
	if err != nil {
		return "", err
	}
	for _, k := range b.Phones {
		if slices.ContainsFunc(ready, func(h handset) bool { return h.ID == k.Serial }) {
			continue
		}
		note := ""
		if k.Key == b.Default {
			note = ", default"
		}
		fmt.Fprintf(&s, "not connected: %s (%s, serial %s%s)\n", k.Key, k.Name, k.Serial, note)
	}
	return s.String(), nil
}

// runPhones is `cordd phones [default KEY]`.
func runPhones(args []string) error {
	if os.Geteuid() == 0 {
		return errors.New("run this without sudo: the phone list belongs to your user")
	}
	a, err := newADB("")
	if err != nil {
		return err
	}
	ctx := context.Background()
	switch {
	case len(args) == 0:
	case len(args) == 2 && args[0] == "default":
		if _, _, err := a.handsets(ctx); err != nil { // enroll a new phone first
			return err
		}
		if _, err := a.editBook(ctx, func(b *phoneBook) error {
			k, ok := b.key(args[1])
			if !ok {
				k, ok = b.serial(args[1])
			}
			if !ok {
				return fmt.Errorf("no phone has the key %q, run cordd phones to list them", args[1])
			}
			b.Default = k.Key
			return nil
		}); err != nil {
			return err
		}
	default:
		return errors.New("usage: cordd phones [default KEY]")
	}
	list, err := a.phoneList(ctx)
	fmt.Print(list)
	return err
}
