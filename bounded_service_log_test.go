//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestBoundedServiceLogRotationAndPermissions(t *testing.T) {
	dir := t.TempDir()
	l := newBoundedServiceLog(dir)
	l.maxBytes = 2048

	for i := 0; i < 300; i++ {
		msg := fmt.Sprintf("seq=%d %s", i, strings.Repeat("a", 200))
		if err := l.append(msg); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("directory perms %o, want 700", info.Mode().Perm())
	}

	found := 0
	for _, name := range []string{"service.log", "service.log.1", "service.log.2"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		found++
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s perms %o, want 600", name, info.Mode().Perm())
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if len(line) > int(l.maxBytes) {
				t.Errorf("%s line too long: %d > %d", name, len(line), l.maxBytes)
			}
		}
	}
	if found < 3 {
		t.Fatalf("expected rotation across 3 files, got %d", found)
	}
}

func TestBoundedServiceLogRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.log")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "service.log")); err != nil {
		t.Fatal(err)
	}
	l := newBoundedServiceLog(dir)
	if err := l.append("should not be written"); err == nil {
		t.Fatal("symlink accepted as managed log")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "keep" {
		t.Fatalf("target modified: %q %v", data, err)
	}
}

func TestBoundedServiceLogConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	l := newBoundedServiceLog(dir)
	const writers, perWriter = 30, 30

	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < perWriter; j++ {
				if err := l.append(fmt.Sprintf("w=%d j=%d", w, j)); err != nil {
					t.Errorf("append: %v", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	data, err := os.ReadFile(filepath.Join(dir, "service.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != writers*perWriter {
		t.Fatalf("got %d lines, want %d", len(lines), writers*perWriter)
	}
	for _, line := range lines {
		if !strings.Contains(line, "event_id=") || !strings.Contains(line, " pid=") {
			t.Fatalf("malformed line: %q", line)
		}
	}
}