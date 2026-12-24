package goserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goprotocol"
)

func TestWebE2EEv2AESGCMAndChaCha20WithPFSAndDowngradeRejection(t *testing.T) {
	s, client, origin := webFixture(t)
	if err := s.Initialize(true, true); err != nil {
		t.Fatal(err)
	}

	// 1. Create invite and verify URL fragment (#pair=...&k=...) and compact Code (<token>.<k>).
	inv, err := s.web.createInvite()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(inv.URL)
	if err != nil {
		t.Fatal(err)
	}
	frag, err := url.ParseQuery(u.Fragment)
	if err != nil {
		t.Fatal(err)
	}
	token := frag.Get("pair")
	e2eeKey := frag.Get("k")
	if len(token) != 43 || len(e2eeKey) != 43 {
		t.Fatalf("unexpected pairing URL fragment: %q", inv.URL)
	}
	if inv.Code != token+"."+e2eeKey {
		t.Fatalf("unexpected pairing code: got %q want %q", inv.Code, token+"."+e2eeKey)
	}

	// 2. Pair once with E2EE enabled.
	if code := webPost(t, client, origin, "/api/pair", map[string]any{
		"token": token,
		"name":  "E2EE Browser",
		"e2ee":  true,
	}); code != http.StatusOK {
		t.Fatalf("pair status %d", code)
	}

	// 3. Verify /api/session advertises e2ee: true and server_id, and /e2ee.js is served.
	resp, err := client.Get(origin + "/api/session")
	if err != nil {
		t.Fatal(err)
	}
	var sessInfo struct {
		E2EE     bool                 `json:"e2ee"`
		ServerID string               `json:"server_id"`
		Device   goprotocol.WebDevice `json:"device"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&sessInfo); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !sessInfo.E2EE || !sessInfo.Device.E2EE || sessInfo.ServerID == "" {
		t.Fatalf("expected E2EE session info with server_id, got %+v", sessInfo)
	}
	jsResp, err := client.Get(origin + "/e2ee.js")
	if err != nil {
		t.Fatal(err)
	}
	jsResp.Body.Close()
	if jsResp.StatusCode != http.StatusOK {
		t.Fatalf("/e2ee.js status %d", jsResp.StatusCode)
	}

	// 4. Downgrade protection: plaintext frame must be rejected for an E2EE device.
	rawDowngrade := webSocket(t, client, origin)
	_ = rawDowngrade.SetDeadline(time.Now().Add(2 * time.Second))
	_ = goprotocol.WriteJSON(rawDowngrade, goprotocol.WireMessage{
		BuildVariant:    s.Build,
		ProtocolVersion: goprotocol.ProtocolVersion,
		RequestID:       1,
		Method:          "ping",
	})
	if _, err := goprotocol.ReadFrame(rawDowngrade); err == nil {
		t.Fatal("server accepted plaintext WebSocket frame on an E2EE-paired device")
	}

	// 5. Transcript binding: wrong server_id must fail server_confirm immediately.
	rawBadTranscript := webSocket(t, client, origin)
	_ = rawBadTranscript.SetDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := clientWebE2EEHandshake(rawBadTranscript, e2eeKey, "wrong-server-id", sessInfo.Device.ID, []string{webE2EECipherAESGCM}); err == nil {
		t.Fatal("expected server_confirm failure for mismatched transcript server_id")
	}

	// 6. Test both native AES-256-GCM (preferred) and ChaCha20-Poly1305 (LAN HTTP fallback)
	// using the single paired device without re-pairing.
	for _, tc := range []struct {
		name    string
		offered []string
		want    string
		marker  string
	}{
		{"aes-256-gcm-preferred", []string{webE2EECipherAESGCM, webE2EECipherChaCha20}, webE2EECipherAESGCM, "WTE2_AESGCM"},
		{"chacha20-fallback", []string{webE2EECipherChaCha20}, webE2EECipherChaCha20, "WTE2_CHACHA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawConn := webSocket(t, client, origin)
			_ = rawConn.SetDeadline(time.Now().Add(4 * time.Second))
			encConn, selected, err := clientWebE2EEHandshake(rawConn, e2eeKey, sessInfo.ServerID, sessInfo.Device.ID, tc.offered)
			if err != nil {
				t.Fatalf("WTE2 handshake (%s): %v", tc.name, err)
			}
			if selected != tc.want {
				t.Fatalf("selected cipher %q, want %q", selected, tc.want)
			}
			openWeb(t, s, encConn)

			id := s.model.SortedTerminalIDs()[0]
			msg := webCall(t, s, encConn, 2, "terminal.attach", map[string]any{"terminal_id": id})
			if msg.OK == nil || !*msg.OK {
				t.Fatalf("encrypted terminal.attach failed: %s", msg.Error)
			}
			params, _ := json.Marshal(map[string]any{
				"command": map[string]any{
					"type":        "terminal.send_text",
					"terminal_id": id,
					"text":        "printf '" + tc.marker + "_%s\\n' OK\n",
				},
			})
			if err := goprotocol.WriteJSON(encConn, goprotocol.WireMessage{
				BuildVariant:    s.Build,
				ProtocolVersion: goprotocol.ProtocolVersion,
				RequestID:       3,
				Method:          "command.dispatch",
				Params:          params,
			}); err != nil {
				t.Fatal(err)
			}
			var output strings.Builder
			_ = encConn.SetReadDeadline(time.Now().Add(4 * time.Second))
			for !strings.Contains(output.String(), tc.marker+"_OK") {
				frame, err := goprotocol.ReadFrame(encConn)
				if err != nil {
					t.Fatalf("encrypted terminal output: %v; got %q", err, output.String())
				}
				if frame.Terminal != nil && frame.Terminal.Kind == goprotocol.OutputEvent {
					output.Write(frame.Terminal.Data)
				}
			}
		})
	}
}

func TestWebE2EEv2KeyDerivationAndRatchet(t *testing.T) {
	rk := bytes.Repeat([]byte{0x33}, 32)
	ss1 := bytes.Repeat([]byte{0x44}, 32)
	ss2 := bytes.Repeat([]byte{0x55}, 32)
	tr := webE2EETranscript(webE2EECipherAESGCM, "srv-1", "dev-1", bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{4}, 32))

	c2s1, s2c1, cf1, err := deriveWebE2EEv2Keys(rk, ss1, tr)
	if err != nil {
		t.Fatal(err)
	}
	c2s2, _, _, err := deriveWebE2EEv2Keys(rk, ss2, tr)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(c2s1, s2c1) || bytes.Equal(c2s1, cf1) {
		t.Fatal("derived directional/confirm keys must be distinct")
	}
	if bytes.Equal(c2s1, c2s2) {
		t.Fatal("ephemeral X25519 shared secret must change session keys (PFS)")
	}
	next, err := ratchetWebE2EEKey(c2s1)
	if err != nil || bytes.Equal(next, c2s1) {
		t.Fatalf("ratchet failed: err=%v", err)
	}
}
