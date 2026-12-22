package goprotocol

import (
	"fmt"
	"slices"
	"testing"
)

// Exhaustively verify Assess() across variant/protocol/signature gates,
// revision states, product version invariance, and capability lattices
// including legacy baseline normalization (which excludes agent-profiles/v1
// and recovery/v1).
func TestCompatibilityProof(t *testing.T) {
	// 1. Gate & revision matrix over realistic client/server defaults
	// (strictly subsuming all bilateral compatibility table cases).
	baseClient := Descriptor{
		BuildVariant:         "dev",
		Version:              "2.0",
		ProtocolVersion:      ProtocolVersion,
		APISignature:         APISignature,
		ServerRevision:       "server-a",
		Capabilities:         ClientCapabilities(),
		RequiredCapabilities: []string{"workspace/v1", "terminal-stream/v1"},
	}
	baseServer := Descriptor{
		BuildVariant:         "dev",
		Version:              "1.0",
		ProtocolVersion:      ProtocolVersion,
		APISignature:         APISignature,
		ServerRevision:       "server-a",
		Capabilities:         ServerCapabilities(),
		RequiredCapabilities: []string{"window-selection/v1"},
	}

	assertAssess := func(c, s Descriptor) {
		t.Helper()
		got := Assess(c, s)
		if got.MissingServer == nil || got.MissingClient == nil {
			t.Fatalf("nil missing slices: %+v", got)
		}
		if got.Reason == "" {
			t.Fatalf("empty reason: %+v", got)
		}
		if c.BuildVariant != s.BuildVariant || c.ProtocolVersion != s.ProtocolVersion || c.APISignature != s.APISignature {
			if got.Compatible || got.RestartRecommended || got.Legacy || len(got.MissingServer) != 0 || len(got.MissingClient) != 0 {
				t.Fatalf("early gate failed for c=%+v s=%+v => %+v", c, s, got)
			}
			return
		}
		wantLegacy := len(s.Capabilities) == 0
		if got.Legacy != wantLegacy {
			t.Fatalf("legacy=%v want %v for s=%+v", got.Legacy, wantLegacy, s)
		}
		provided := s.Capabilities
		if wantLegacy && s.APISignature == APISignature {
			provided = []string{"workspace/v1", "terminal-stream/v1", "window-selection/v1"}
		}
		var wantMissingServer, wantMissingClient []string
		for _, req := range c.RequiredCapabilities {
			if !slices.Contains(provided, req) {
				wantMissingServer = append(wantMissingServer, req)
			}
		}
		for _, req := range s.RequiredCapabilities {
			if !slices.Contains(c.Capabilities, req) {
				wantMissingClient = append(wantMissingClient, req)
			}
		}
		if !slices.Equal(got.MissingServer, wantMissingServer) || !slices.Equal(got.MissingClient, wantMissingClient) {
			t.Fatalf("missing mismatch: got (%v, %v) want (%v, %v)", got.MissingServer, got.MissingClient, wantMissingServer, wantMissingClient)
		}
		wantCompat := len(wantMissingServer) == 0 && len(wantMissingClient) == 0
		wantRestart := wantCompat && (s.ServerRevision == "" || c.ServerRevision != s.ServerRevision)
		if got.Compatible != wantCompat || got.RestartRecommended != wantRestart {
			t.Fatalf("decision mismatch: got %+v want compat=%v restart=%v", got, wantCompat, wantRestart)
		}
		if !wantCompat {
			wantReason := fmt.Sprintf("missing capabilities: server=%v GUI=%v", wantMissingServer, wantMissingClient)
			if got.Reason != wantReason {
				t.Fatalf("reason=%q want %q", got.Reason, wantReason)
			}
		}
	}

	// Exhaustive product over gates, product versions, and revisions.
	cases := 0
	for _, sVar := range []string{"dev", "release"} {
		for _, sProto := range []uint32{ProtocolVersion - 1, ProtocolVersion, ProtocolVersion + 1} {
			for _, sSig := range []string{APISignature, "other/v1"} {
				for _, cVer := range []string{"1.0", "9.0"} {
					for _, sRev := range []string{"", "server-a", "server-b"} {
						for _, legacy := range []bool{false, true} {
							c, s := baseClient, baseServer
							c.Version = cVer
							s.BuildVariant = sVar
							s.ProtocolVersion = sProto
							s.APISignature = sSig
							s.ServerRevision = sRev
							if legacy {
								s.Capabilities = nil
								s.RequiredCapabilities = nil
							}
							assertAssess(c, s)
							cases++
						}
					}
				}
			}
		}
	}

	// 2. Full capability-subset lattice (including legacy baseline exclusion
	// of agent-profiles/v1, recovery/v1, and future/v1).
	serverUniverse := []string{"workspace/v1", "terminal-stream/v1", "window-selection/v1", "agent-profiles/v1", "recovery/v1"}
	clientReqUniverse := []string{"workspace/v1", "agent-profiles/v1", "recovery/v1", "future/v1"}
	clientCapUniverse := []string{"window-selection/v1", "terminal-stream/v1"}
	serverReqUniverse := []string{"window-selection/v1", "future-client/v1"}

	subset := func(universe []string, mask int) []string {
		var out []string
		for i, item := range universe {
			if mask&(1<<i) != 0 {
				out = append(out, item)
			}
		}
		return out
	}

	for sCapMask := 0; sCapMask < (1 << len(serverUniverse)); sCapMask++ {
		for cReqMask := 0; cReqMask < (1 << len(clientReqUniverse)); cReqMask++ {
			c := baseClient
			s := baseServer
			s.Capabilities = subset(serverUniverse, sCapMask)
			c.RequiredCapabilities = subset(clientReqUniverse, cReqMask)
			assertAssess(c, s)
			cases++
			// Verify legacy baseline explicitly excludes agent-profiles/v1 and recovery/v1.
			if sCapMask == 0 {
				s.ServerRevision = ""
				s.RequiredCapabilities = nil
				got := Assess(c, s)
				needsNonBaseline := slices.Contains(c.RequiredCapabilities, "agent-profiles/v1") ||
					slices.Contains(c.RequiredCapabilities, "recovery/v1") ||
					slices.Contains(c.RequiredCapabilities, "future/v1")
				if got.Compatible == needsNonBaseline || !got.Legacy {
					t.Fatalf("legacy baseline leak for req=%v: %+v", c.RequiredCapabilities, got)
				}
				// Legacy with non-current matching APISignature does NOT receive current baseline.
				cOld, sOld := c, s
				cOld.APISignature = "water-control/legacy"
				sOld.APISignature = "water-control/legacy"
				assertAssess(cOld, sOld)
				cases++
			}
		}
	}

	for cCapMask := 0; cCapMask < (1 << len(clientCapUniverse)); cCapMask++ {
		for sReqMask := 0; sReqMask < (1 << len(serverReqUniverse)); sReqMask++ {
			c := baseClient
			s := baseServer
			c.Capabilities = subset(clientCapUniverse, cCapMask)
			s.RequiredCapabilities = subset(serverReqUniverse, sReqMask)
			assertAssess(c, s)
			cases++
		}
	}

	// Verify ServerCapabilities/ClientCapabilities baseline compatibility.
	if got := Assess(baseClient, baseServer); !got.Compatible || got.RestartRecommended || got.Legacy {
		t.Fatalf("default descriptors incompatible: %+v", got)
	}
	// GUI-only product version upgrade must never recommend restart.
	upgraded := baseClient
	upgraded.Version = "99.0"
	if got := Assess(upgraded, baseServer); !got.Compatible || got.RestartRecommended {
		t.Fatalf("GUI-only version change triggered restart: %+v", got)
	}
	t.Logf("compatibility cases=%d", cases)
}
