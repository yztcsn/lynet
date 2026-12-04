// Package discover resolves the current heartbeat server from the public
// fallback page. It is used when a client cannot reach its configured server
// and the server-side migration push cannot be delivered.
package discover

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// URL returns the heartbeat server when normal signalling is unavailable.
const URL = "https://example.invalid/discovery1"

// DefaultPort is the project default heartbeat port.
const DefaultPort = 7788

var (
	quotedFieldRE  = regexp.MustCompile(`(?i)"(?:server|heartbeat|heartbeat_server|addr|address|endpoint)"\s*:\s*"([^"]+)"`)
	labeledFieldRE = regexp.MustCompile(`(?i)(?:server|heartbeat|heartbeat_server|addr|address|endpoint)\s*[:=]\s*([A-Za-z0-9][A-Za-z0-9.\-]*)(?::(\d{2,5}))?`)
	hostPortRE     = regexp.MustCompile(`\b((?:\d{1,3}\.){3}\d{1,3}|(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,}):(\d{2,5})\b`)
	labelRE        = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// NormalizeServer accepts "host", "host:port" or a URL and returns host:port.
func NormalizeServer(input string, defaultPort int) (string, error) {
	if defaultPort <= 0 || defaultPort > 65535 {
		defaultPort = DefaultPort
	}
	v := strings.TrimSpace(input)
	v = strings.TrimSuffix(v, "/")
	if i := strings.Index(v, "://"); i >= 0 {
		v = v[i+3:]
	}
	v = strings.TrimSpace(v)
	if v == "" || strings.ContainsAny(v, "/ \t\r\n") {
		return "", fmt.Errorf("invalid server address")
	}
	host, port, err := net.SplitHostPort(v)
	if err != nil {
		if strings.Count(v, ":") > 1 {
			return "", fmt.Errorf("invalid server address: %w", err)
		}
		host, port = v, strconv.Itoa(defaultPort)
	}
	host = strings.Trim(host, "[]")
	if !validHost(host) {
		return "", fmt.Errorf("invalid server host")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "", fmt.Errorf("invalid server port")
	}
	return net.JoinHostPort(host, strconv.Itoa(p)), nil
}

func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return true
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		// Plain hostnames are allowed on a LAN.
		return labelRE.MatchString(host)
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || !labelRE.MatchString(l) {
			return false
		}
	}
	return true
}

// Parse extracts a host:port pair from the fallback page body. Labelled
// fields take priority over a bare address so links in the page cannot win.
func Parse(body string) (string, error) {
	if m := quotedFieldRE.FindStringSubmatch(body); len(m) == 2 {
		if v, err := NormalizeServer(m[1], DefaultPort); err == nil {
			return v, nil
		}
	}
	for _, m := range labeledFieldRE.FindAllStringSubmatch(body, -1) {
		v := m[1]
		if m[2] != "" {
			v += ":" + m[2]
		}
		if v, err := NormalizeServer(v, DefaultPort); err == nil && acceptable(v) {
			return v, nil
		}
	}
	for _, m := range hostPortRE.FindAllStringSubmatch(body, -1) {
		v := m[1] + ":" + m[2]
		if out, err := NormalizeServer(v, DefaultPort); err == nil && acceptable(out) {
			return out, nil
		}
	}
	return "", fmt.Errorf("no heartbeat server found in fallback page")
}

func acceptable(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	// The discovery page itself must not be mistaken for the heartbeat server.
	if strings.EqualFold(host, "example.invalid") && port != strconv.Itoa(DefaultPort) {
		return false
	}
	return true
}

// Server fetches the fallback page and parses a heartbeat server address.
func Server(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fallback page returned %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	return Parse(string(b))
}
