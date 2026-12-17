package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func streamingReadahead(capacity transferCapacity, fileLength int64) int64 {
	if os.Getenv("ANIRIUM_E2E_CHILD") == "1" {
		return mediaReadahead(capacity)
	}
	readahead := int64(6 << 20)
	if capacity.Samples >= 3 && capacity.BytesPerSecond > 0 && !math.IsNaN(capacity.BytesPerSecond) && !math.IsInf(capacity.BytesPerSecond, 0) {
		target := int64(capacity.BytesPerSecond * 4)
		if target > readahead {
			readahead = target
		}
	}
	if readahead > 24<<20 {
		readahead = 24 << 20
	}
	if fileLength > 0 && readahead > fileLength/4 {
		quarter := fileLength / 4
		minCap := int64(4 << 20)
		if fileLength < minCap {
			minCap = fileLength
		}
		if quarter < minCap {
			readahead = minCap
		} else {
			readahead = quarter
		}
	}
	return readahead
}

type seekableMediaInput struct {
	name         string
	benchmarkKey string
	length       int64
	open         func(context.Context) (io.ReadSeekCloser, error)
}

// This private listener is for media workers, never the Player. Unpredictable
// URLs have generation lifetime; each HTTP range owns an independent reader.
type progressiveInputServer struct {
	ctx      context.Context
	server   *http.Server
	baseURL  string
	mu       sync.Mutex
	inputs   map[string]seekableMediaInput
	urls     map[string]string
	slots    chan struct{}
	done     chan struct{}
	retired  chan struct{}
	closed   bool
	handlers sync.WaitGroup
}

func newProgressiveInputServer(ctx context.Context) (*progressiveInputServer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	input := &progressiveInputServer{ctx: ctx, baseURL: "http://" + listener.Addr().String(), inputs: map[string]seekableMediaInput{}, urls: map[string]string{}, slots: make(chan struct{}, 24), done: make(chan struct{}), retired: make(chan struct{})}
	input.server = &http.Server{Handler: http.HandlerFunc(input.serveHTTP), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	context.AfterFunc(ctx, func() {
		input.mu.Lock()
		input.closed = true
		input.mu.Unlock()
		_ = input.server.Close()
		input.handlers.Wait()
		close(input.retired)
	})
	go func() { defer close(input.done); _ = input.server.Serve(listener) }()
	return input, nil
}

func (server *progressiveInputServer) register(source string, input seekableMediaInput) (string, error) {
	server.mu.Lock()
	defer server.mu.Unlock()
	if err := server.ctx.Err(); err != nil {
		return "", err
	}
	if existing := server.urls[source]; existing != "" {
		return existing, nil
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	path := "/input/" + hex.EncodeToString(secret[:])
	server.inputs[path] = input
	server.urls[source] = server.baseURL + path
	return server.urls[source], nil
}

func (server *progressiveInputServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Origin") != "" || r.URL.RawQuery != "" {
		http.Error(w, "Private media worker endpoint", http.StatusForbidden)
		return
	}
	server.mu.Lock()
	input, exists := server.inputs[r.URL.Path]
	if server.closed {
		exists = false
	}
	if exists {
		server.handlers.Add(1)
	}
	server.mu.Unlock()
	if !exists {
		http.NotFound(w, r)
		return
	}
	defer server.handlers.Done()
	if strings.Count(r.Header.Get("Range"), ",") > 7 {
		http.Error(w, "Too many ranges", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	select {
	case server.slots <- struct{}{}:
		defer func() { <-server.slots }()
	case <-r.Context().Done():
		return
	}
	reader, err := input.open(r.Context())
	if err != nil {
		http.Error(w, "Media input unavailable", http.StatusServiceUnavailable)
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, input.name, time.Time{}, &boundedMediaReader{
		reader: reader, length: input.length, now: time.Now,
		observeRead: func(offset int64, bytes int, elapsed time.Duration, err error) {
			canceled := r.Context().Err() != nil
			if input.benchmarkKey != "" && (offset == 0 || canceled || elapsed >= 2*time.Second) {
				globalMagnetBenchmarks.RecordRead(input.benchmarkKey, elapsed, canceled || err != nil)
			}
			if elapsed < 2*time.Second {
				return
			}
			outcome := "ready"
			if err != nil {
				outcome = "read-error"
			}
			if canceled {
				outcome = "canceled"
			}
			// No path, source title, URL, info hash or raw error is recorded.
			appendLog(fmt.Sprintf("Progressive media read offset=%d bytes=%d elapsed_ms=%d outcome=%s", offset, bytes, elapsed.Milliseconds(), outcome))
		},
	})
}

// File readers in the torrent dependency can read across a file boundary. Do
// not allow a worker to see neighboring files or seek outside its selected one.
type boundedMediaReader struct {
	reader      io.ReadSeeker
	length      int64
	pos         int64
	now         func() time.Time
	observeRead func(int64, int, time.Duration, error)
}

func (reader *boundedMediaReader) Read(buffer []byte) (int, error) {
	if reader.pos >= reader.length {
		return 0, io.EOF
	}
	if int64(len(buffer)) > reader.length-reader.pos {
		buffer = buffer[:reader.length-reader.pos]
	}
	var started time.Time
	if reader.observeRead != nil && reader.now != nil {
		started = reader.now()
	}
	n, err := reader.reader.Read(buffer)
	if !started.IsZero() {
		reader.observeRead(reader.pos, n, reader.now().Sub(started), err)
	}
	reader.pos += int64(n)
	return n, err
}

func (reader *boundedMediaReader) Seek(offset int64, whence int) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = reader.pos
	case io.SeekEnd:
		base = reader.length
	default:
		return reader.pos, fmt.Errorf("invalid seek mode")
	}
	if offset < -base || offset > reader.length-base {
		return reader.pos, fmt.Errorf("seek outside selected file")
	}
	pos, err := reader.reader.Seek(base+offset, io.SeekStart)
	if err == nil {
		reader.pos = pos
	}
	return pos, err
}

func newDirectMediaHTTPClient() *http.Client {
	dialer := newProviderNetworkDialer()
	return &http.Client{
		Transport: providerTransport{transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
		}},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if !isDirectHTTPSMediaURL(req.URL.String()) {
				return fmt.Errorf("disallowed media redirect")
			}
			return nil
		},
	}
}

func resolveDirectMediaHTTP(ctx context.Context, client *http.Client, rawURL string) (string, int64, string, error) {
	if !isDirectHTTPSMediaURL(rawURL) {
		return "", 0, "", fmt.Errorf("invalid direct media url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return "", 0, "", err
	}
	resp, err := client.Do(req)
	if err == nil {
		finalURL := resp.Request.URL.String()
		length := resp.ContentLength
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && length > 0 {
			name := filepath.Base(resp.Request.URL.Path)
			if name == "" || name == "." || name == "/" {
				name = "stream.mp4"
			}
			return finalURL, length, name, nil
		}
	}
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, "", err
	}
	req2.Header.Set("Range", "bytes=0-0")
	resp2, err := client.Do(req2)
	if err != nil {
		return "", 0, "", err
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusPartialContent && resp2.StatusCode != http.StatusOK {
		return "", 0, "", fmt.Errorf("direct media status %d", resp2.StatusCode)
	}
	var length int64 = resp2.ContentLength
	if cr := resp2.Header.Get("Content-Range"); cr != "" {
		if idx := strings.LastIndex(cr, "/"); idx >= 0 {
			if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64); parseErr == nil && parsed > 0 {
				length = parsed
			}
		}
	}
	if length <= 0 {
		return "", 0, "", fmt.Errorf("direct media length unknown")
	}
	finalURL := resp2.Request.URL.String()
	name := filepath.Base(resp2.Request.URL.Path)
	if name == "" || name == "." || name == "/" {
		name = "stream.mp4"
	}
	return finalURL, length, name, nil
}

type directHTTPRangeReader struct {
	ctx       context.Context
	client    *http.Client
	url       string
	length    int64
	pos       int64
	body      io.ReadCloser
	bodyAtPos int64
}

func (r *directHTTPRangeReader) closeBody() {
	if r.body != nil {
		_ = r.body.Close()
		r.body = nil
	}
}

func (r *directHTTPRangeReader) Read(p []byte) (int, error) {
	if r.pos >= r.length {
		return 0, io.EOF
	}
	if r.body == nil || r.bodyAtPos != r.pos {
		r.closeBody()
		req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", r.pos))
		resp, err := r.client.Do(req)
		if err != nil {
			return 0, err
		}
		if resp.StatusCode != http.StatusPartialContent && !(r.pos == 0 && resp.StatusCode == http.StatusOK) {
			resp.Body.Close()
			return 0, fmt.Errorf("unexpected range status %d", resp.StatusCode)
		}
		r.body = resp.Body
		r.bodyAtPos = r.pos
	}
	n, err := r.body.Read(p)
	r.pos += int64(n)
	r.bodyAtPos += int64(n)
	if err != nil && err != io.EOF {
		r.closeBody()
	}
	return n, err
}

func (r *directHTTPRangeReader) Seek(offset int64, whence int) (int64, error) {
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = r.pos + offset
	case io.SeekEnd:
		target = r.length + offset
	default:
		return r.pos, fmt.Errorf("invalid seek whence")
	}
	if target < 0 || target > r.length {
		return r.pos, fmt.Errorf("seek out of range")
	}
	if target != r.pos {
		r.closeBody()
		r.pos = target
	}
	return r.pos, nil
}

func (r *directHTTPRangeReader) Close() error {
	r.closeBody()
	return nil
}

func newProgressiveMediaInputCache(ctx context.Context) *mediaInputCache {
	var once sync.Once
	var server *progressiveInputServer
	var serverErr error
	directClient := newDirectMediaHTTPClient()
	load := func(waiter context.Context, source string, _ int) (string, error) {
		resolved := resolveMediaSource(source)
		if resolved.DirectURL != "" {
			finalURL, length, name, err := resolveDirectMediaHTTP(waiter, directClient, resolved.DirectURL)
			if err != nil {
				return "", err
			}
			once.Do(func() { server, serverErr = newProgressiveInputServer(ctx) })
			if serverErr != nil {
				return "", serverErr
			}
			return server.register(source, seekableMediaInput{
				name:   name,
				length: length,
				open: func(request context.Context) (io.ReadSeekCloser, error) {
					return &directHTTPRangeReader{
						ctx:    request,
						client: directClient,
						url:    finalURL,
						length: length,
					}, nil
				},
			})
		}
		swarmMu.RLock()
		client := torrentClient
		swarmMu.RUnlock()
		if client == nil {
			return "", fmt.Errorf("torrent client unavailable")
		}
		tor, err := addPlaybackTorrent(waiter, client, resolved.Magnet)
		if err != nil {
			return "", err
		}
		select {
		case <-tor.GotInfo():
		case <-waiter.Done():
			return "", waiter.Err()
		case <-time.After(25 * time.Second):
			return "", fmt.Errorf("metadata timeout")
		}
		video, err := selectSourceVideo(ctx, tor.Files(), source)
		if err != nil || video == nil {
			return "", fmt.Errorf("selected video unavailable: %v", err)
		}
		registerSequentialFile(source, video)
		epKey := currentEpisodeRetentionKey()
		if epKey != "" {
			if dropHashes := globalEpisodeRetention.recordAccess(epKey, tor.InfoHash().HexString()); len(dropHashes) > 0 {
				go dropRetainedHashes(dropHashes)
			}
			if !testing.Testing() && os.Getenv("ANIRIUM_E2E_CHILD") != "1" {
				go globalEpisodeStorage.recordEpisodeFile(epKey, resolved.Magnet, video.DisplayPath())
			}
		}
		once.Do(func() { server, serverErr = newProgressiveInputServer(ctx) })
		if serverErr != nil {
			return "", serverErr
		}
		return server.register(source, seekableMediaInput{name: filepath.Base(video.DisplayPath()), benchmarkKey: resolved.Magnet, length: video.Length(), open: func(request context.Context) (io.ReadSeekCloser, error) {
			reader := video.NewReader()
			reader.SetContext(request)
			reader.SetResponsive()
			swarmMu.RLock()
			capacity := observedTransferCapacity
			swarmMu.RUnlock()
			reader.SetReadahead(streamingReadahead(capacity, video.Length()))
			return reader, nil
		}})
	}
	// URL inputs own no copied file. Their listener/readers retire with ctx.
	cache := newMediaInputCache(ctx, load, func(string) {})
	cache.waitRetired = func() {
		// Context must already be canceled. Prevent a late loader from opening
		// a listener after retirement, or join an initialization in progress.
		once.Do(func() { serverErr = context.Canceled })
		if server != nil {
			<-server.retired
		}
	}
	return cache
}
