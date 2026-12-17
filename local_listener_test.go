package main

import (
	"fmt"
	"net"
	"testing"
	"time"
)

func TestPlayerHTTPListenerSupportsLoopbackAndLAN(t *testing.T) {
	listener, err := listenLocalPlayerHTTP(0)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.IsUnspecified() || address.Port == 0 {
		t.Fatalf("Player API must listen on IPv4 interfaces for LAN access: %v", listener.Addr())
	}
	connection, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", fmt.Sprint(address.Port)), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	connection.Close()
}

func TestPlayerHTTPListenerRejectsInvalidPort(t *testing.T) {
	for _, port := range []int{-1, 65536} {
		listener, err := listenLocalPlayerHTTP(port)
		if listener != nil {
			listener.Close()
		}
		if err == nil {
			t.Fatalf("invalid port accepted: %d", port)
		}
	}
}
