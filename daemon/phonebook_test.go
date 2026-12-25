package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDefaultPhone(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	a, devices, calls := twoPhones(t)
	a.bookPath = filepath.Join(t.TempDir(), "Cord", "phones.json")
	check := func(list, want, serial, fail string) {
		t.Helper()
		connect(t, devices, list)
		h, err := a.resolve(t.Context(), want)
		if fail != "" {
			if err == nil || !strings.Contains(err.Error(), fail) {
				t.Fatalf("%q: got %v, %v", want, h, err)
			}
		} else if err != nil || h.Serial != serial {
			t.Fatalf("%q: got %v, %v", want, h, err)
		}
	}
	check(both, "", "", "none is the default") // two new phones: don't guess
	check(realme, "", "REALME", "")            // alone, so it becomes the default
	check(both, "", "REALME", "")
	check(both, "samsung", "SAMSUNG", "")
	check(wifi+realme, "samsung", "10.0.0.2:4001", "")
	check(wifi, "", "", "default phone realme is not ready") // never the other one
	check(wifi, "realme", "", "not ready")
	check(cable, "", "", "default phone realme is not ready")

	set := func(key string) {
		if _, err := a.editBook(t.Context(), func(b *phoneBook) error { b.Default = key; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	set("samsung")
	check(both, "", "SAMSUNG", "")
	check(wifi+realme, "", "10.0.0.2:4001", "")
	if s, err := a.defaultSerial(); s != "SAMSUNG" || err != nil {
		t.Fatal(s, err)
	}

	// The default on a cable costs one adb call.
	before, _ := os.ReadFile(calls)
	check(both, "", "SAMSUNG", "")
	after, _ := os.ReadFile(calls)
	if n := strings.Count(string(after[len(before):]), "\n"); n != 1 {
		t.Fatalf("%d adb calls", n)
	}
	connect(t, devices, realme)
	if got, err := a.phoneList(t.Context()); err != nil || !strings.Contains(got, "realme (realme RMX3241, serial REALME, cable)") || !strings.Contains(got, "not connected: samsung (samsung SM-M315F, serial SAMSUNG, default)") {
		t.Fatal(got, err)
	}
	if err := os.WriteFile(a.bookPath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	check(both, "", "", "phone list")
	if b, _ := os.ReadFile(a.bookPath); string(b) != "{" {
		t.Fatal("replaced a damaged phone list")
	}
}

func TestPhoneKeys(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	a := &ADB{bookPath: filepath.Join(t.TempDir(), "phones.json")}
	// Several hosts can meet new phones at the same moment.
	var wg sync.WaitGroup
	for _, id := range []string{"A", "B", "C", "A", "B", "C"} {
		wg.Go(func() {
			if err := a.enroll(context.Background(), []handset{{ID: id, Name: "samsung SM-1", asked: true}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	b, err := a.book()
	if err != nil || len(b.Phones) != 3 {
		t.Fatal(b, err)
	}
	for _, key := range []string{"samsung", "samsung-2", "SAMSUNG-3", b.Default} {
		if _, ok := b.key(key); !ok {
			t.Errorf("no key %q in %v", key, b)
		}
	}
	// A phone that did not answer gets no key, as its serial is only an address.
	if err := a.enroll(t.Context(), []handset{{ID: "10.0.0.2:1", Name: "SM_1"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := a.book(); len(b.Phones) != 3 {
		t.Fatal(b)
	}
}
