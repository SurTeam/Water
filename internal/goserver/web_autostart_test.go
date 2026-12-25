package goserver

import (
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goconfig"
)

func TestWebAutostartPreferenceKeepsPortAndRunningListener(t *testing.T) {
	s, client, origin := webFixture(t)
	s.ConfigPath = filepath.Join(t.TempDir(), "config.json")
	cfg := goconfig.Default()
	cfg.Web = s.web.config()
	if err := goconfig.Save(s.ConfigPath, cfg); err != nil {
		t.Fatal(err)
	}
	listener := s.web.listeners[0]
	for _, enabled := range []bool{true, false, true} {
		web := s.web.config()
		web.Enabled = enabled
		if err := s.web.configure(web); err != nil {
			t.Fatal(err)
		}
		if len(s.web.listeners) == 0 || s.web.listeners[0] != listener || s.web.status().State != "running" {
			t.Fatal("saving startup preference restarted the listener")
		}
		saved, err := goconfig.Load(s.ConfigPath)
		if err != nil || saved.Web.Enabled != enabled || saved.Web.Origin() != origin {
			t.Fatalf("saved Web=%+v err=%v", saved.Web, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := goconfig.Load(s.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewWithConfig(filepath.Join("/tmp", "water-web-restart-"+s.InstanceID.String()+".sock"), saved)
	restarted.ConfigPath = s.ConfigPath
	done := make(chan error, 1)
	go func() { done <- restarted.ListenAndServe() }()
	t.Cleanup(func() {
		_ = restarted.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("restart cleanup timed out")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		response, err := client.Get(origin + "/")
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("restart HTTP status %d", response.StatusCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Web did not autostart at persisted port: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if restarted.web.status().PublicURL != origin {
		t.Fatal("restart changed saved address/port")
	}
}

func TestWebConfigureRestartsRunningListener(t *testing.T) {
	dir := t.TempDir()
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	_ = reservation.Close()
	cfg := goconfig.Default()
	cfg.Shell.Program = "/bin/sh"
	cfg.Web = goconfig.WebConfig{ListenAddress: "127.0.0.1", ListenPort: port}
	s := NewWithConfig(filepath.Join(dir, "control.sock"), cfg)
	s.ConfigPath = filepath.Join(dir, "config.json")
	if err := goconfig.Save(s.ConfigPath, s.Config); err != nil {
		t.Fatal(err)
	}
	if err := s.web.start(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	oldListener := s.web.listeners[0]

	// Switching the listening interface restarts the listener automatically.
	next := s.web.config()
	next.ListenAddress = "0.0.0.0"
	if err := s.web.configure(next); err != nil {
		t.Fatalf("configure while running: %v", err)
	}
	if st := s.web.status(); st.State != "running" || len(s.web.listeners) == 0 || s.web.listeners[0] == oldListener {
		t.Fatalf("listener did not restart: %+v", st)
	}
	saved, err := goconfig.Load(s.ConfigPath)
	if err != nil || saved.Web.ListenAddress != "0.0.0.0" {
		t.Fatalf("saved Web=%+v err=%v", saved.Web, err)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/", nil)
	req.Host = "100.64.1.2:" + strconv.Itoa(port)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wildcard IP-literal Host status=%d", resp.StatusCode)
	}

	// A new listener that cannot bind restores the previous running listener.
	occupied, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	busyPort := occupied.Addr().(*net.TCPAddr).Port
	bad := s.web.config()
	bad.ListenPort = busyPort
	if err := s.web.configure(bad); err == nil {
		t.Fatal("occupied port accepted")
	}
	if st := s.web.status(); st.State != "running" || st.ListenAddress != net.JoinHostPort("0.0.0.0", strconv.Itoa(port)) {
		t.Fatalf("previous listener not restored: %+v", st)
	}
	if s.web.config().ListenPort != port {
		t.Fatal("failed configure changed active port")
	}
	saved, err = goconfig.Load(s.ConfigPath)
	if err != nil || saved.Web.ListenPort != port || saved.Web.ListenAddress != "0.0.0.0" {
		t.Fatalf("failed configure did not restore saved Web=%+v err=%v", saved.Web, err)
	}
}
