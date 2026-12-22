package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The unprivileged host keeps opted-in displays alive across stdio client
// exits. It has no TCP port and does not depend on the tethering daemon.
func cordCache() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "Cord")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0700)
}

func runMCP() error {
	conn, err := dialHost()
	if err != nil {
		return err
	}
	defer conn.Close()
	// EOF or termination of either side releases just this client's lease.
	result := make(chan error, 2)
	go func() { _, err := io.Copy(conn, os.Stdin); result <- err }()
	go func() { _, err := io.Copy(os.Stdout, conn); result <- err }()
	return <-result
}

func dialHost() (net.Conn, error) {
	dir, err := cordCache()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return nil, err
	}
	// Upgrading cordd should never route new clients to old tool schemas.
	suffix := ""
	if mode := os.Getenv("CORD_DISPLAY_BACKEND"); mode == "native" || mode == "scrcpy" {
		suffix = "-" + mode
	}
	path := filepath.Join(dir, fmt.Sprintf("host-%x%s.sock", fi.ModTime().UnixNano(), suffix))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := phoneLock(ctx, "host")
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		return conn, nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	cmd := exec.Command(exe, "session-host", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go cmd.Wait()
	for ctx.Err() == nil {
		conn, err = net.DialTimeout("unix", path, time.Second)
		if err == nil {
			return conn, nil
		}
		time.Sleep(40 * time.Millisecond)
	}
	return nil, fmt.Errorf("start session host: %w", err)
}

func runHost(path string) error {
	dir, err := cordCache()
	if err != nil {
		return err
	}
	if filepath.Dir(path) != dir {
		return errors.New("invalid session socket directory")
	}
	adb, err := newADB("")
	if err != nil {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	pool := &sessionPool{ui: &uiBridge{}}
	defer pool.shutdown()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() { <-ctx.Done(); listener.Close() }()
	var clients atomic.Int32
	for number := 1; ; number++ {
		listener.SetDeadline(time.Now().Add(20 * time.Second))
		conn, err := listener.AcceptUnix()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			pool.mu.Lock()
			idle := clients.Load() == 0 && len(pool.live) == 0
			pool.mu.Unlock()
			if idle {
				return nil
			}
			continue
		}
		if err != nil {
			return err
		}
		clients.Add(1)
		go func() {
			defer clients.Add(-1)
			defer conn.Close()
			p := &phone{adb: adb, sessions: pool, client: fmt.Sprint(number)}
			defer pool.release(p.client)
			server := p.server()
			defer p.runtime.close()
			_ = server.Run(ctx, &mcp.IOTransport{Reader: conn, Writer: conn})
		}()
	}
}
