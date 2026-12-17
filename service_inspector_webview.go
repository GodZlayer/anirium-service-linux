//go:build windows

package main

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/jchv/go-webview2/pkg/edge"
)

var (
	inspectorWebViewMu  sync.Mutex
	inspectorWebView    *edge.Chromium
	inspectorWebUIReady bool
	inspectorWebUIURL   string
)

func initInspectorWebView(hwnd uintptr, url string) bool {
	if hwnd == 0 || url == "" {
		return false
	}
	chromium := edge.NewChromium()
	if dataDir, err := os.UserConfigDir(); err == nil && dataDir != "" {
		chromium.DataPath = filepath.Join(dataDir, "Anirium", "webview2")
	}
	if !chromium.Embed(hwnd) {
		return false
	}
	chromium.Resize()
	chromium.Navigate(url)

	inspectorWebViewMu.Lock()
	inspectorWebView = chromium
	inspectorWebUIReady = true
	inspectorWebViewMu.Unlock()
	return true
}

func resizeInspectorWebView() {
	inspectorWebViewMu.Lock()
	c := inspectorWebView
	inspectorWebViewMu.Unlock()
	if c != nil {
		c.Resize()
	}
}

func isInspectorWebViewActive() bool {
	inspectorWebViewMu.Lock()
	active := inspectorWebUIReady && inspectorWebView != nil
	inspectorWebViewMu.Unlock()
	return active
}
