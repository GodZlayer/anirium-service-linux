package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var nativeInspector struct {
	sync.RWMutex
	snapshot  inspectorSnapshot
	connected bool
}

// The inspector uses its own loopback-only listener and a per-process secret.
// Account and session details are never broadcast on the Player's /ws hub.
func startNativeInspectorStream() error {
	var secretBytes [32]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		return err
	}
	secret := hex.EncodeToString(secretBytes[:])
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	handler := nativeInspectorHandler(secret)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	address := "ws://" + listener.Addr().String() + "/"
	inspectorWebUIURL = "http://" + listener.Addr().String() + "/ui?token=" + secret
	go consumeNativeInspectorStream(address, secret)
	return nil
}

func nativeInspectorHandler(secret string) http.Handler {
	return nativeInspectorHandlerWithSnapshot(secret, snapshotInspector)
}

func nativeInspectorHandlerWithSnapshot(secret string, snapshot func() inspectorSnapshot) http.Handler {
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		return origin == "http://"+r.Host
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/assets/logo.png" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write(logoData)
			return
		}
		if r.URL.Path == "/assets/logo-text.png" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write(logoTextData)
			return
		}
		if r.URL.Path == "/assets/favicon.ico" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "image/x-icon")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write(iconData)
			return
		}
		if r.URL.Path == "/ui" {
			if r.Method != http.MethodGet || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(secret)) != 1 {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(inspectorHTMLDocument))
			return
		}
		authorizedHeader := subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) == 1
		authorizedQuery := r.URL.Path == "/ws" && subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(secret)) == 1
		if r.Method != http.MethodGet || (!authorizedHeader && !authorizedQuery) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			_ = conn.SetReadDeadline(time.Now().Add(45 * time.Second))
			conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(45 * time.Second)) })
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		last := ""
		for {
			data, err := json.Marshal(snapshot())
			if err != nil {
				return
			}
			if string(data) != last {
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if conn.WriteMessage(websocket.TextMessage, data) != nil {
					return
				}
				last = string(data)
			}
			select {
			case <-closed:
				return
			case <-ticker.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					return
				}
			}
		}
	})
}

func consumeNativeInspectorStream(address, secret string) {
	headers := http.Header{"Authorization": []string{"Bearer " + secret}}
	for {
		conn, _, err := websocket.DefaultDialer.Dial(address, headers)
		if err == nil {
			for {
				var snapshot inspectorSnapshot
				if err = conn.ReadJSON(&snapshot); err != nil {
					break
				}
				nativeInspector.Lock()
				nativeInspector.snapshot = snapshot
				nativeInspector.connected = true
				nativeInspector.Unlock()
				if globalHwnd != 0 {
					procInvalidateRect.Call(uintptr(globalHwnd), 0, 0)
				}
			}
			_ = conn.Close()
		}
		nativeInspector.Lock()
		nativeInspector.connected = false
		nativeInspector.Unlock()
		if globalHwnd != 0 {
			procInvalidateRect.Call(uintptr(globalHwnd), 0, 0)
		}
		time.Sleep(time.Second)
	}
}
