package goconfig

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// The target server owns the HTTP listener and optional HTTPS certificate paths.
// PublicURL is read only for migration from the previous single-address format.
type WebConfig struct {
	Enabled       bool   `json:"enabled"`
	ListenAddress string `json:"listen_address"`
	ListenPort    int    `json:"listen_port"`
	TLS           bool   `json:"tls"`
	TLSCertFile   string `json:"tls_cert_file"`
	TLSKeyFile    string `json:"tls_key_file"`
	PublicURL     string `json:"public_url,omitempty"`
}

func (c *WebConfig) UnmarshalJSON(data []byte) error {
	type plain WebConfig
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*c = WebConfig(value)
	return nil
}

func (c WebConfig) Normalized() WebConfig {
	c.ListenAddress = strings.TrimSpace(c.ListenAddress)
	c.TLSCertFile = strings.TrimSpace(c.TLSCertFile)
	c.TLSKeyFile = strings.TrimSpace(c.TLSKeyFile)
	legacy := strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
	if legacy != "" && c.ListenPort == 0 {
		u, err := url.Parse(legacy)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" || strings.HasSuffix(u.Host, ":") {
			c.PublicURL = legacy
			return c
		}
		port := u.Port()
		if port == "" {
			port = "80"
			if u.Scheme == "https" {
				port = "443"
			}
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			c.PublicURL = legacy
			return c
		}
		c.ListenAddress = u.Hostname()
		c.ListenPort = n
		c.TLS = u.Scheme == "https"
	}
	c.PublicURL = ""
	if c.ListenAddress == "" && c.ListenPort == 0 {
		c.ListenAddress = "127.0.0.1"
		c.ListenPort = 8080
	}
	if hosts := normalizeListenAddresses(c.ListenAddress); len(hosts) > 0 {
		c.ListenAddress = strings.Join(hosts, ",")
	}
	return c
}

func normalizeListenAddresses(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		h := strings.TrimSpace(part)
		if h == "" {
			continue
		}
		h = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"))
		if ip := net.ParseIP(h); ip != nil {
			h = ip.String()
		}
		if seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

func (c WebConfig) ListenAddresses() []string {
	c = c.Normalized()
	return normalizeListenAddresses(c.ListenAddress)
}

func validateListenHost(host string) error {
	if host == "" || strings.ContainsAny(host, "/@?#\\ \t\r\n,") {
		return fmt.Errorf("HTTP listen address must be an IP address or hostname, without scheme or port")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsMulticast() {
			return fmt.Errorf("HTTP listen address cannot be multicast")
		}
		return nil
	}
	for _, r := range host {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-') {
			return fmt.Errorf("HTTP listen address must be an IP address or hostname, without scheme or port")
		}
	}
	return nil
}

func (c WebConfig) Validate() error {
	c = c.Normalized()
	if c.PublicURL != "" {
		return fmt.Errorf("legacy Web address must be a valid HTTP or HTTPS origin")
	}
	hosts := c.ListenAddresses()
	if len(hosts) == 0 {
		return fmt.Errorf("HTTP listen address must be an IP address or hostname, without scheme or port")
	}
	if len(hosts) > 32 {
		return fmt.Errorf("too many HTTP listen addresses (max 32)")
	}
	for _, host := range hosts {
		if err := validateListenHost(host); err != nil {
			return err
		}
	}
	if c.ListenPort < 1 || c.ListenPort > 65535 {
		return fmt.Errorf("HTTP listen port must be between 1 and 65535")
	}
	if c.TLS && (c.TLSCertFile == "" || c.TLSKeyFile == "") {
		return fmt.Errorf("Web TLS certificate and key files are required")
	}
	return nil
}

func (c WebConfig) BindAddresses() ([]string, error) {
	c = c.Normalized()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	hosts := c.ListenAddresses()
	hasWildcardV4 := false
	hasWildcardV6 := false
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil && ip.IsUnspecified() {
			if ip.To4() != nil {
				hasWildcardV4 = true
			} else {
				hasWildcardV6 = true
			}
		}
	}
	port := strconv.Itoa(c.ListenPort)
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		ip := net.ParseIP(h)
		if hasWildcardV6 && ip != nil && !ip.IsUnspecified() {
			continue
		}
		if hasWildcardV4 && ip != nil && !ip.IsUnspecified() && ip.To4() != nil {
			continue
		}
		out = append(out, net.JoinHostPort(h, port))
	}
	return out, nil
}

func (c WebConfig) BindAddress() (string, error) {
	addrs, err := c.BindAddresses()
	if err != nil {
		return "", err
	}
	return addrs[0], nil
}
func (c WebConfig) UsesTLS() bool { return c.Normalized().TLS }

func (c WebConfig) OriginForHost(host string) string {
	c = c.Normalized()
	scheme := "http"
	defaultPort := 80
	if c.TLS {
		scheme = "https"
		defaultPort = 443
	}
	if c.ListenPort != defaultPort {
		host = net.JoinHostPort(host, strconv.Itoa(c.ListenPort))
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}

// Origin is an access address, never the editable listener configuration.
// A wildcard listener's concrete access origins are chosen on the target server.
func (c WebConfig) Origin() string {
	c = c.Normalized()
	hosts := c.ListenAddresses()
	if len(hosts) == 0 {
		return c.OriginForHost(c.ListenAddress)
	}
	primary := hosts[0]
	for _, h := range hosts {
		ip := net.ParseIP(h)
		if ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() && ip.To4() != nil {
			primary = h
			break
		}
	}
	return c.OriginForHost(primary)
}
