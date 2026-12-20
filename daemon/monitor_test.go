package main

import (
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"
)

func TestSessionPanel(t *testing.T) {
	d := &displaySession{id: 7, done: make(chan struct{})}
	s := &sessionPool{live: map[string]*displaySession{"prefs": d}}
	p := &phone{owner: d, display: d.id, sessions: s}
	request := func(cmd string) monitorReply {
		t.Helper()
		client, server := net.Pipe()
		defer client.Close()
		client.SetDeadline(time.Now().Add(time.Second))
		go p.handlePanel(server, "prefs")
		if _, err := fmt.Fprintln(client, cmd); err != nil {
			t.Fatal(err)
		}
		var reply monitorReply
		if err := json.NewDecoder(client).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if got := request("info"); got.Name != "prefs" || got.Display != 7 || got.Preview != nil {
		t.Fatal(got)
	}
	d.busy.Lock()
	if got := request("close"); got.Error == "" {
		t.Fatal("closed a busy session")
	}
	d.busy.Unlock()
	// A stale close request must not close a new session with the same name.
	next := &displaySession{id: 8, done: make(chan struct{})}
	s.live["prefs"] = next
	if got := request("close"); got.Error == "" || s.live["prefs"] != next {
		t.Fatal("closed a different display")
	}
	close(next.done)
	p.owner = next
	p.display = next.id
	if got := request("close"); got.Error != "" || len(s.live) != 0 {
		t.Fatal(got)
	}
}
