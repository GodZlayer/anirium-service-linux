//go:build linux

package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

var inspectorWebUIURL string

// hideConsoleWindow is a no-op on POSIX: there is no console window to hide.
func hideConsoleWindow() {}

// focusExistingInstance asks a running instance to reopen its UI and reports
// whether another instance was already serving the port.
func focusExistingInstance(port int) bool {
	uiClient := &http.Client{Timeout: 500 * time.Millisecond}
	resp, err := uiClient.Post(fmt.Sprintf("http://127.0.0.1:%d/ui/show", port), "application/json", nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// showNativeWindow reopens the web UI in the default browser.
func showNativeWindow() {
	if inspectorWebUIURL == "" {
		return
	}
	if err := openBrowser(inspectorWebUIURL); err != nil {
		fmt.Fprintf(os.Stderr, "opening browser: %v\n", err)
	}
}

// refreshInspectorWindow is a no-op: the web UI needs no native repaint.
func refreshInspectorWindow() {}

// refreshNativeWindowLocale is a no-op: the web UI reads /ui/locale directly.
func refreshNativeWindowLocale() {}

// initNativeWindow serves the UI in the default browser instead of a Win32
// HWND, then blocks until interrupted so the P2P/HTTP servers stay alive.
func initNativeWindow(port int) {
	globalPort = port
	if err := startNativeInspectorStream(); err != nil {
		fmt.Fprintf(os.Stderr, "inspector stream: %v\n", err)
	}
	url := inspectorWebUIURL
	if url == "" {
		time.Sleep(200 * time.Millisecond)
		url = inspectorWebUIURL
	}
	if url != "" {
		fmt.Fprintf(os.Stderr, "Inspector UI: %s\n", url)
		appendLog("Inspector UI: " + url)
		if err := openBrowser(url); err != nil {
			fmt.Fprintf(os.Stderr, "opening browser: %v\n", err)
		}
	} else {
		fmt.Fprintln(os.Stderr, "inspector UI unavailable")
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
}

func openBrowser(url string) error {
	launchers := []struct {
		name string
		args []string
	}{
		{"xdg-open", nil},
		{"gio", []string{"open"}},
		{"sensible-browser", nil},
		{"x-www-browser", nil},
		{"firefox", nil},
		{"chromium", nil},
		{"google-chrome", nil},
	}
	for _, launcher := range launchers {
		path, err := exec.LookPath(launcher.name)
		if err != nil {
			continue
		}
		args := append([]string{}, launcher.args...)
		args = append(args, url)
		return exec.Command(path, args...).Start()
	}
	return fmt.Errorf("no browser launcher found")
}
