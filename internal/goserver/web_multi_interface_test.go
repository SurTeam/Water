package goserver

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/SurTeam/Water/internal/goconfig"
)

func TestWebMultiInterfaceConfigOriginsAndDiscovery(t *testing.T) {
	// Default must remain 127.0.0.1, never 0.0.0.0.
	def := (goconfig.WebConfig{}).Normalized()
	if def.ListenAddress != "127.0.0.1" {
		t.Fatalf("default listen_address = %q, want 127.0.0.1", def.ListenAddress)
	}

	// Comma-separated multi-interface normalization, deduplication and origin derivation.
	cfg := (goconfig.WebConfig{
		ListenAddress: " 127.0.0.1 , 192.0.2.10 , 127.0.0.1 , 198.51.100.5 ",
		ListenPort:    8080,
	}).Normalized()
	if cfg.ListenAddress != "127.0.0.1,192.0.2.10,198.51.100.5" {
		t.Fatalf("normalized listen_address = %q", cfg.ListenAddress)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	binds, err := cfg.BindAddresses()
	if err != nil {
		t.Fatalf("BindAddresses failed: %v", err)
	}
	if len(binds) != 3 || binds[0] != "127.0.0.1:8080" || binds[1] != "192.0.2.10:8080" || binds[2] != "198.51.100.5:8080" {
		t.Fatalf("unexpected binds: %v", binds)
	}
	primary, allowed, urls, err := webAccessOriginsList(cfg)
	if err != nil {
		t.Fatalf("webAccessOriginsList failed: %v", err)
	}
	wantPrimary := cfg.OriginForHost("192.0.2.10")
	if primary != wantPrimary {
		t.Fatalf("primary origin = %q, want %q", primary, wantPrimary)
	}
	for _, host := range []string{"127.0.0.1", "localhost", "192.0.2.10", "198.51.100.5"} {
		want := cfg.OriginForHost(host)
		if _, ok := allowed[want]; !ok {
			t.Fatalf("missing allowed origin %q in %v", want, allowed)
		}
	}
	if len(urls) != 3 {
		t.Fatalf("expected 3 concrete public URLs, got %v", urls)
	}

	// Wildcard 0.0.0.0 collapses redundant specific IPv4 addresses on bind.
	wild := goconfig.WebConfig{ListenAddress: "0.0.0.0,127.0.0.1", ListenPort: 8080}
	wBinds, err := wild.BindAddresses()
	if err != nil {
		t.Fatalf("wildcard BindAddresses failed: %v", err)
	}
	if len(wBinds) != 1 || wBinds[0] != "0.0.0.0:8080" {
		t.Fatalf("expected wildcard collapse to [0.0.0.0:8080], got %v", wBinds)
	}

	// Interface discovery includes loopback and opt-in 0.0.0.0.
	ifaces := webAvailableInterfaces()
	hasLoopback, hasAll := false, false
	for _, it := range ifaces {
		if it.Address == "127.0.0.1" {
			hasLoopback = true
		}
		if it.Address == "0.0.0.0" && it.Kind == "all" {
			hasAll = true
		}
	}
	if !hasLoopback || !hasAll {
		t.Fatalf("webAvailableInterfaces missing loopback or all: %+v", ifaces)
	}
}

func TestWebServiceMultiListenerServeAndStop(t *testing.T) {
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	listenAddr := "127.0.0.1"
	wantListeners := 1
	if v6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port))); err == nil {
		_ = v6.Close()
		listenAddr = "127.0.0.1,::1"
		wantListeners = 2
	}

	cfg := goconfig.Default()
	cfg.Web = goconfig.WebConfig{ListenAddress: listenAddr, ListenPort: port}
	s := NewWithConfig(t.TempDir()+"/water.sock", cfg)
	defer s.Close()

	if err := s.web.start(); err != nil {
		t.Fatalf("web.start(%q) failed: %v", listenAddr, err)
	}
	st := s.web.status()
	if st.State != "running" || len(st.ListenAddresses) != wantListeners {
		t.Fatalf("unexpected status: %+v", st)
	}
	resp, err := http.Get(cfg.Web.OriginForHost("127.0.0.1") + "/")
	if err != nil {
		t.Fatalf("GET 127.0.0.1 failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET 127.0.0.1 status = %d", resp.StatusCode)
	}
	if wantListeners == 2 {
		resp6, err := http.Get(cfg.Web.OriginForHost("::1") + "/")
		if err != nil {
			t.Fatalf("GET ::1 failed: %v", err)
		}
		_ = resp6.Body.Close()
		if resp6.StatusCode != 200 {
			t.Fatalf("GET ::1 status = %d", resp6.StatusCode)
		}
	}
	s.web.stop()
	if got := s.web.status().State; got != "stopped" {
		t.Fatalf("expected stopped after stop(), got %q", got)
	}
}

func TestWebServiceIgnoresMissingSavedInterfacesOnStart(t *testing.T) {
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	// Persist a multi-interface config where 192.0.2.99 does not exist on this host.
	configPath := t.TempDir() + "/config.json"
	saved := goconfig.WebConfig{
		ListenAddress: "127.0.0.1,192.0.2.99",
		ListenPort:    port,
	}
	if err := goconfig.SaveWeb(configPath, saved); err != nil {
		t.Fatalf("SaveWeb failed: %v", err)
	}
	loaded, err := goconfig.Load(configPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Web.ListenAddress != "127.0.0.1,192.0.2.99" {
		t.Fatalf("persisted listen_address = %q, want 127.0.0.1,192.0.2.99", loaded.Web.ListenAddress)
	}

	s := NewWithConfig(t.TempDir()+"/water.sock", loaded)
	defer s.Close()
	if err := s.web.start(); err != nil {
		t.Fatalf("web.start should ignore missing saved interface, got error: %v", err)
	}
	st := s.web.status()
	if st.State != "running" || len(st.ListenAddresses) != 1 || st.ListenAddresses[0] != net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) {
		t.Fatalf("expected only active 127.0.0.1 listener, got %+v", st)
	}
	s.web.stop()

	// If ALL saved concrete interfaces disappeared, fall back cleanly to 127.0.0.1 (never 0.0.0.0).
	onlyMissing := goconfig.WebConfig{ListenAddress: "192.0.2.99", ListenPort: port}
	filtered := filterActiveListenConfig(onlyMissing, map[string]bool{"127.0.0.1": true})
	if filtered.ListenAddress != "127.0.0.1" {
		t.Fatalf("expected fallback to 127.0.0.1, got %q", filtered.ListenAddress)
	}
}

func TestWebWildcardAcceptsIPLiteralHosts(t *testing.T) {
	cfg := goconfig.WebConfig{ListenAddress: "0.0.0.0", ListenPort: 8080}
	origin, origins, _, err := webAccessOriginsList(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if origin == "" {
		t.Fatal("missing wildcard origin")
	}
	wild := &webService{cfg: cfg, origins: origins, wildcardListen: true}
	handler := wild.handler()
	for _, tc := range []struct {
		host string
		want int
	}{
		{"100.64.1.2:8080", http.StatusOK},
		{"[fd7a:115c:a1e0::1]:8080", http.StatusOK},
		{"evil.example:8080", http.StatusMisdirectedRequest},
		{"100.64.1.2:9090", http.StatusMisdirectedRequest},
		{"0.0.0.0:8080", http.StatusMisdirectedRequest},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/", nil)
		r.Host = tc.host
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		if rec.Code != tc.want {
			t.Fatalf("Host %q: status %d, want %d", tc.host, rec.Code, tc.want)
		}
	}

	r := httptest.NewRequest(http.MethodPost, "http://100.64.1.2:8080/api/pair", nil)
	r.Host = "100.64.1.2:8080"
	r.Header.Set("Origin", "http://100.64.1.2:8080")
	if !wild.sameOrigin(r) {
		t.Fatal("wildcard sameOrigin rejected IP-literal origin")
	}
	r.Header.Set("Origin", "http://evil.example:8080")
	if wild.sameOrigin(r) {
		t.Fatal("wildcard sameOrigin accepted foreign origin")
	}

	concrete := &webService{cfg: cfg, origins: origins, wildcardListen: false}
	r2 := httptest.NewRequest(http.MethodGet, "http://100.64.1.2:8080/", nil)
	r2.Host = "100.64.1.2:8080"
	rec := httptest.NewRecorder()
	concrete.handler().ServeHTTP(rec, r2)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Fatalf("concrete listener accepted unlisted Host: %d", rec.Code)
	}

	if !wildcardHostAllowed("http", "100.64.1.2", 80) || !wildcardHostAllowed("http", "100.64.1.2:80", 80) {
		t.Fatal("default HTTP port should be accepted")
	}
	if wildcardHostAllowed("http", "100.64.1.2:81", 80) {
		t.Fatal("wrong port should be rejected")
	}
	if wildcardHostAllowed("http", "localhost", 8080) || wildcardHostAllowed("http", "100.64.1.2", 8080) {
		t.Fatal("non-matching default port should be rejected")
	}
}
