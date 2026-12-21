package handler

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/gmliy/aclex/apps/api/pkg/security"
)

// clearProxyEnv makes guardedDialContext take the pinning path even on
// machines (like CI sandboxes) that export proxy variables.
func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}
}

func TestGuardedDialRejectsBlockedIPs(t *testing.T) {
	clearProxyEnv(t)
	dial := guardedDialContext(false, &net.Dialer{Timeout: 2 * time.Second})
	for _, addr := range []string{
		"127.0.0.1:443",
		"10.0.0.1:443",
		"192.168.1.1:443",
		"169.254.169.254:80",
		"[::1]:443",
		"localhost:443",
	} {
		conn, err := dial(context.Background(), "tcp", addr)
		if conn != nil {
			conn.Close()
			t.Errorf("dial %s succeeded, want SSRF rejection", addr)
		}
		if !errors.Is(err, security.ErrSSRFBlocked) {
			t.Errorf("dial %s error = %v, want ErrSSRFBlocked", addr, err)
		}
	}
}

func TestGuardedDialAllowPrivateAndProxyBypass(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	clearProxyEnv(t)
	dial := guardedDialContext(true, &net.Dialer{Timeout: 2 * time.Second})
	conn, err := dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("allowPrivate dial to local listener failed: %v", err)
	}
	conn.Close()

	// With a proxy configured the dial target is the proxy itself, which
	// may be a private/local address: no pinning, no blocked-IP check.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:3128")
	dial = guardedDialContext(false, &net.Dialer{Timeout: 2 * time.Second})
	conn, err = dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("proxy-env dial to local listener failed: %v", err)
	}
	conn.Close()
}

func TestOrderIPsIPv4First(t *testing.T) {
	ips := []net.IPAddr{
		{IP: net.ParseIP("2606:4700:4700::1111")},
		{IP: net.ParseIP("1.1.1.1")},
		{IP: net.ParseIP("2606:4700:4700::1001")},
		{IP: net.ParseIP("1.0.0.1")},
	}
	ordered := orderIPsIPv4First(ips)
	want := []string{"1.1.1.1", "1.0.0.1", "2606:4700:4700::1111", "2606:4700:4700::1001"}
	if len(ordered) != len(want) {
		t.Fatalf("ordered %v, want %v", ordered, want)
	}
	for i, w := range want {
		if ordered[i].IP.String() != w {
			t.Errorf("ordered[%d] = %s, want %s", i, ordered[i].IP, w)
		}
	}
}
