package goprotocol

import "time"

const WebCapability = "web-access/v1"
const WebTLSImportCapability = "web-tls-import/v1"
const WebE2EECapability = "web-e2ee/v1"

type WebInterface struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Kind    string `json:"kind"` // "lan", "vpn", "loopback", "ipv6", "all"
}

type WebStatus struct {
	State           string   `json:"state"`
	ListenAddress   string   `json:"listen_address"`
	ListenAddresses []string `json:"listen_addresses,omitempty"`
	PublicURL       string   `json:"public_url"`
	PublicURLs      []string `json:"public_urls,omitempty"`
	Error           string   `json:"error,omitempty"`
}

type WebPairing struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	Code      string    `json:"code,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

type WebDevice struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	E2EE      bool      `json:"e2ee,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}
