package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type partyHost struct {
	listener    net.Listener
	server      *http.Server
	fingerprint string
}

// advertise publishes only connection metadata using the host's own account
// credentials. Advertisements expire on the site unless refreshed.
func (h *partyHost) advertise(ctx context.Context, client *http.Client, coreURL, roomCode, serviceToken, deviceID, endpoint string) error {
	if client == nil || roomCode == "" || serviceToken == "" || deviceID == "" || endpoint == "" {
		return errors.New("invalid party advertisement")
	}
	for _, c := range strings.ToUpper(roomCode) {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return errors.New("invalid room code")
		}
	}
	encoded, err := json.Marshal(map[string]string{"endpoint": endpoint, "fingerprint": h.fingerprint})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(coreURL, "/")+"/api/watch-party/rooms/"+url.PathEscape(strings.ToUpper(roomCode))+"/service-discovery", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+serviceToken)
	req.Header.Set("X-Anirium-Device", deviceID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("party advertisement denied")
	}
	return nil
}

func (h *partyHost) refreshAdvertisement(ctx context.Context, client *http.Client, coreURL, roomCode, serviceToken, deviceID, endpoint string) error {
	if err := h.advertise(ctx, client, coreURL, roomCode, serviceToken, deviceID, endpoint); err != nil {
		return err
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := h.advertise(ctx, client, coreURL, roomCode, serviceToken, deviceID, endpoint); err != nil {
				return err
			}
		}
	}
}

// startPartyHost exposes only the party transport on a separate TLS listener.
// The caller owns discovery and must advertise the resulting certificate hash.
func startPartyHost(ctx context.Context, room *partyRoom, listenAddress string) (*partyHost, error) {
	if room == nil || room.transport == nil {
		return nil, errors.New("invalid party room")
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: serial, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return nil, err
	}
	certificate := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: privateKey}
	sum := sha256.Sum256(der)
	server := &http.Server{Handler: room.transport, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 * 1024, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}}
	host := &partyHost{listener: listener, server: server, fingerprint: hex.EncodeToString(sum[:])}
	go func() { _ = server.Serve(tls.NewListener(listener, server.TLSConfig)) }()
	go func() { <-ctx.Done(); room.close(); _ = server.Close() }()
	return host, nil
}
