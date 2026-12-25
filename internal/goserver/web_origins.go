package goserver

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/goprotocol"
)

func webAvailableInterfaces() []goprotocol.WebInterface {
	interfaces, err := net.Interfaces()
	if err != nil {
		return []goprotocol.WebInterface{
			{Name: "Loopback", Address: "127.0.0.1", Kind: "loopback"},
			{Name: "All interfaces", Address: "0.0.0.0", Kind: "all"},
		}
	}
	seen := map[string]bool{}
	var items []goprotocol.WebInterface
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			candidate, _, err := net.ParseCIDR(address.String())
			if err != nil {
				continue
			}
			if candidate.IsUnspecified() || candidate.IsMulticast() || candidate.IsLinkLocalUnicast() {
				continue
			}
			addr := candidate.String()
			if seen[addr] {
				continue
			}
			seen[addr] = true
			kind := "lan"
			if candidate.IsLoopback() {
				kind = "loopback"
			} else if candidate.To4() == nil {
				kind = "ipv6"
			} else if iface.Flags&net.FlagPointToPoint != 0 {
				kind = "vpn"
			}
			items = append(items, goprotocol.WebInterface{
				Name:    iface.Name,
				Address: addr,
				Kind:    kind,
			})
			if len(items) >= 64 {
				break
			}
		}
	}
	kindRank := func(kind string) int {
		switch kind {
		case "lan":
			return 0
		case "vpn":
			return 1
		case "ipv6":
			return 2
		case "loopback":
			return 3
		default:
			return 4
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return kindRank(items[i].Kind) < kindRank(items[j].Kind)
	})
	if !seen["127.0.0.1"] {
		items = append(items, goprotocol.WebInterface{Name: "Loopback", Address: "127.0.0.1", Kind: "loopback"})
	}
	items = append(items, goprotocol.WebInterface{Name: "All interfaces", Address: "0.0.0.0", Kind: "all"})
	return items
}

func webActiveInterfaceIPs() map[string]bool {
	active := map[string]bool{}
	for _, it := range webAvailableInterfaces() {
		if it.Kind != "all" {
			active[it.Address] = true
		}
	}
	return active
}

// filterActiveListenConfig drops saved concrete interface IPs that are no
// longer present on this host (e.g. after switching Wi-Fi or VPN). If all
// saved concrete IPs disappeared, it falls back to 127.0.0.1 (never 0.0.0.0).
func filterActiveListenConfig(cfg goconfig.WebConfig, activeIPs map[string]bool) goconfig.WebConfig {
	cfg = cfg.Normalized()
	hosts := cfg.ListenAddresses()
	if len(hosts) == 0 {
		return cfg
	}
	kept := make([]string, 0, len(hosts))
	for _, h := range hosts {
		ip := net.ParseIP(h)
		if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || activeIPs[ip.String()] {
			kept = append(kept, h)
		}
	}
	if len(kept) == 0 {
		// For HTTPS, never silently fall back to another interface that doesn't
		// match the configured TLS host/certificate. For plain HTTP, fall back
		// safely to 127.0.0.1 (never 0.0.0.0).
		if cfg.UsesTLS() {
			return cfg
		}
		kept = []string{"127.0.0.1"}
	}
	cfg.ListenAddress = kept[0]
	for _, h := range kept[1:] {
		cfg.ListenAddress += "," + h
	}
	return cfg.Normalized()
}

// The startup origin set covers addresses owned by this server: wildcard
// listeners include every local interface address, and multi-interface
// listeners include every selected interface. Wildcard handlers additionally
// accept IP-literal Host/Origin values on the listening port via
// wildcardHostAllowed for addresses that are not on a local interface.
// Resolve this once on startup, outside both HTTP handling and the GUI frame.
func webAccessOrigins(cfg goconfig.WebConfig) (string, map[string]struct{}, error) {
	origin, origins, _, err := webAccessOriginsList(cfg)
	return origin, origins, err
}

func webAccessOriginsList(cfg goconfig.WebConfig) (string, map[string]struct{}, []string, error) {
	cfg = cfg.Normalized()
	hosts := cfg.ListenAddresses()
	if len(hosts) == 0 {
		return "", nil, nil, fmt.Errorf("HTTP listen address is required")
	}
	origins := map[string]struct{}{}
	concrete := []string{}
	concreteSeen := map[string]bool{}
	addConcrete := func(h string) {
		if !concreteSeen[h] {
			concreteSeen[h] = true
			concrete = append(concrete, h)
		}
		origins[cfg.OriginForHost(h)] = struct{}{}
	}
	addLocalWildcard := func(ipv4Only bool) error {
		interfaces, err := net.Interfaces()
		if err != nil {
			return err
		}
		discovered := []string{}
		pointToPoint := map[string]bool{}
		for _, iface := range interfaces {
			if iface.Flags&net.FlagUp == 0 {
				continue
			}
			addresses, err := iface.Addrs()
			if err != nil {
				return err
			}
			for _, address := range addresses {
				candidate, _, err := net.ParseCIDR(address.String())
				if err != nil {
					continue
				}
				if candidate.IsUnspecified() || candidate.IsMulticast() || candidate.IsLinkLocalUnicast() {
					continue
				}
				if ipv4Only && candidate.To4() == nil {
					continue
				}
				discovered = append(discovered, candidate.String())
				pointToPoint[candidate.String()] = iface.Flags&net.FlagPointToPoint != 0
				if len(discovered) > 256 {
					return fmt.Errorf("too many HTTP access addresses")
				}
			}
		}
		sort.SliceStable(discovered, func(i, j int) bool {
			rank := func(host string) int {
				v := net.ParseIP(host)
				if v.IsLoopback() {
					return 3
				}
				if v.To4() == nil {
					return 2
				}
				if pointToPoint[host] {
					return 1
				}
				return 0
			}
			return rank(discovered[i]) < rank(discovered[j])
		})
		if len(discovered) == 0 {
			return fmt.Errorf("HTTP wildcard listener has no usable local address")
		}
		for _, h := range discovered {
			addConcrete(h)
		}
		origins[cfg.OriginForHost("localhost")] = struct{}{}
		return nil
	}

	hasLoopback := false
	for _, h := range hosts {
		ip := net.ParseIP(h)
		if ip != nil && ip.IsUnspecified() {
			if err := addLocalWildcard(ip.To4() != nil); err != nil {
				return "", nil, nil, err
			}
			continue
		}
		addConcrete(h)
		if ip != nil && ip.IsLoopback() {
			hasLoopback = true
		}
	}
	if hasLoopback {
		origins[cfg.OriginForHost("localhost")] = struct{}{}
	}
	if len(concrete) == 0 {
		return "", nil, nil, fmt.Errorf("HTTP listener has no usable access address")
	}
	// Prefer a concrete non-loopback IPv4 address for the primary pairing URL.
	sort.SliceStable(concrete, func(i, j int) bool {
		rank := func(host string) int {
			v := net.ParseIP(host)
			if v == nil {
				return 0
			}
			if v.IsLoopback() {
				return 3
			}
			if v.To4() == nil {
				return 2
			}
			return 1
		}
		return rank(concrete[i]) < rank(concrete[j])
	})
	publicURLs := make([]string, 0, len(concrete))
	for _, h := range concrete {
		publicURLs = append(publicURLs, cfg.OriginForHost(h))
	}
	return publicURLs[0], origins, publicURLs, nil
}

// wildcardHostAllowed accepts IP-literal Host headers for wildcard listeners.
// A wildcard listener can be reached through addresses that are not present on
// a local interface (userspace Tailscale/sing-box endpoints, port forwarding,
// or interfaces added after startup), so the startup snapshot of local
// interface addresses cannot enumerate every valid Host. DNS rebinding needs a
// hostname, so allowing IP literals on the listening port keeps hostname
// rebinding rejected while supporting those transports.
func wildcardHostAllowed(scheme, host string, listenPort int) bool {
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	name := host
	port := defaultPort
	if h, p, err := net.SplitHostPort(host); err == nil {
		name, port = h, p
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		name = host[1 : len(host)-1]
	}
	if port != strconv.Itoa(listenPort) {
		return false
	}
	ip := net.ParseIP(name)
	return ip != nil && !ip.IsUnspecified() && !ip.IsMulticast()
}

func (w *webService) originLocked() string {
	if w.publicOrigin != "" {
		return w.publicOrigin
	}
	for _, h := range w.cfg.ListenAddresses() {
		if ip := net.ParseIP(h); ip != nil && ip.IsUnspecified() {
			return ""
		}
	}
	return w.cfg.Origin()
}
