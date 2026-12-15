package gouiapp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SurTeam/Water/internal/gobuild"
	"github.com/SurTeam/Water/internal/goprotocol"
)

func TestSiblingResolutionReportsMissingCandidatePaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	_, err := resolveSiblingServer(filepath.Join(dir, "water-test-gui"), "dev")
	if err == nil {
		t.Fatal("missing sibling accepted")
	}
	for _, name := range []string{"water-srv-dev", "water-server"} {
		if !strings.Contains(err.Error(), filepath.Join(dir, name)) {
			t.Fatalf("missing candidate absent from diagnostic: %v", err)
		}
	}
}

func TestSiblingResolutionSkipsStaleServerBeforeRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	preferred := filepath.Join(dir, "water-srv-dev")
	if err := os.WriteFile(preferred, []byte("#!/bin/sh\necho 'old server has no descriptor' >&2\nexit 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	descriptor := goprotocol.Descriptor{BuildVariant: "dev", ServerRevision: gobuild.ServerRevision, ProtocolVersion: goprotocol.ProtocolVersion, APISignature: goprotocol.APISignature, Capabilities: goprotocol.ServerCapabilities()}
	raw, _ := json.Marshal(descriptor)
	current := filepath.Join(dir, "water-server")
	if err := os.WriteFile(current, []byte("#!/bin/sh\nprintf '%s\\n' '"+string(raw)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := resolveSiblingServer(filepath.Join(dir, "water-test-gui"), "dev")
	if err != nil || got != current {
		t.Fatalf("matching sibling was not selected: %s err=%v", got, err)
	}
	descriptor.BuildVariant = "release"
	raw, _ = json.Marshal(descriptor)
	if err := os.WriteFile(current, []byte("#!/bin/sh\nprintf '%s\\n' '"+string(raw)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSiblingServer(filepath.Join(dir, "water-test-gui"), "dev"); err == nil {
		t.Fatal("release server accepted for dev GUI")
	}
}

func TestResolveServerCommandPrefersMergedMainBinary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	descriptor := goprotocol.Descriptor{BuildVariant: "dev", ServerRevision: gobuild.ServerRevision, ProtocolVersion: goprotocol.ProtocolVersion, APISignature: goprotocol.APISignature, Capabilities: goprotocol.ServerCapabilities()}
	raw, _ := json.Marshal(descriptor)
	merged := filepath.Join(dir, "water-dev")
	script := "#!/bin/sh\nif [ \"$1\" = \"--internal-server\" ] && [ \"$2\" = \"--server-info\" ]; then printf '%s\\n' '" + string(raw) + "'; exit 0; fi\nexit 2\n"
	if err := os.WriteFile(merged, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	gotPath, gotPrefix, err := resolveServerCommand(merged, "dev")
	if err != nil {
		t.Fatalf("resolveServerCommand failed: %v", err)
	}
	if gotPath != merged || len(gotPrefix) != 1 || gotPrefix[0] != "--internal-server" {
		t.Fatalf("unexpected server command: path=%q prefix=%v", gotPath, gotPrefix)
	}
}

func TestLocalRestartPreflightAcceptsMergedMainBinary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	descriptor := goprotocol.Descriptor{BuildVariant: "release", ServerRevision: gobuild.ServerRevision, ProtocolVersion: goprotocol.ProtocolVersion, APISignature: goprotocol.APISignature, Capabilities: goprotocol.ServerCapabilities()}
	raw, _ := json.Marshal(descriptor)
	merged := filepath.Join(dir, "water")
	script := "#!/bin/sh\nif [ \"$1\" = \"--internal-server\" ] && [ \"$2\" = \"--server-info\" ]; then printf '%s\\n' '" + string(raw) + "'; exit 0; fi\nexit 2\n"
	if err := os.WriteFile(merged, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := preflightLocalServerRestart(merged, "release"); err != nil {
		t.Fatalf("local restart preflight rejected merged binary without sibling water-server: %v", err)
	}
	if err := preflightLocalServerRestart(merged, "dev"); err == nil {
		t.Fatal("local restart preflight accepted release merged binary for dev variant")
	} else if !strings.Contains(err.Error(), merged+" --internal-server") {
		t.Fatalf("preflight diagnostic missing merged binary failure: %v", err)
	}
}
