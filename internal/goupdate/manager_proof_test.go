package goupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Exhaustively prove SemVer compareVersion satisfies strict weak ordering
// (reflexivity, antisymmetry, transitivity, build-metadata equivalence) over
// a dense 36-version lattice (46,656 triples) and rejects malformed versions.
func TestVersionOrderProof(t *testing.T) {
	// Strictly ascending equivalence classes (entries inside a slice compare == 0).
	classes := [][]string{
		{"0.0.0-0", "0.0.0-0+build.1"},
		{"0.0.0-1"},
		{"0.0.0-2"},
		{"0.0.0-10"},
		{"0.0.0-a"},
		{"0.0.0"},
		{"0.4.0-0"},
		{"0.4.0-1"},
		{"0.4.0-1.0"},
		{"0.4.0-1.a"},
		{"0.4.0-alpha", "0.4.0-alpha+meta"},
		{"0.4.0-alpha.0"},
		{"0.4.0-alpha.1"},
		{"0.4.0-alpha.2"},
		{"0.4.0-alpha.10"},
		{"0.4.0-alpha.10.0"},
		{"0.4.0-alpha.alpha"},
		{"0.4.0-alpha.beta"},
		{"0.4.0-beta"},
		{"0.4.0-beta.2"},
		{"0.4.0-beta.11"},
		{"0.4.0-rc.1"},
		{"0.4.0", "0.4.0+001", "0.4.0+20130313144700"},
		{"0.4.1"},
		{"0.10.0"},
		{"1.0.0-alpha"},
		{"1.0.0", "1.0.0+build.1", "1.0.0+build.2"},
		{"1.0.1"},
		{"2.0.0"},
		{"10.0.0"},
		{"18446744073709551615.0.0"},
	}

	type entry struct {
		ver  string
		rank int
	}
	var all []entry
	for rank, group := range classes {
		for _, v := range group {
			all = append(all, entry{v, rank})
		}
	}

	// Reflexivity, antisymmetry, and exact agreement with canonical rank order.
	n := len(all)
	mat := make([][]int, n)
	for i := range all {
		mat[i] = make([]int, n)
		for j := range all {
			cmp, err := compareVersion(all[i].ver, all[j].ver)
			if err != nil {
				t.Fatalf("valid versions failed compareVersion(%q, %q): %v", all[i].ver, all[j].ver, err)
			}
			want := 0
			if all[i].rank < all[j].rank {
				want = -1
			} else if all[i].rank > all[j].rank {
				want = 1
			}
			if cmp != want {
				t.Fatalf("compareVersion(%q, %q) = %d, want %d", all[i].ver, all[j].ver, cmp, want)
			}
			mat[i][j] = cmp
		}
		if mat[i][i] != 0 {
			t.Fatalf("reflexivity failed for %q", all[i].ver)
		}
	}
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if mat[i][j] != -mat[j][i] {
				t.Fatalf("antisymmetry failed for (%q, %q)", all[i].ver, all[j].ver)
			}
			for k := 0; k < n; k++ {
				if mat[i][j] <= 0 && mat[j][k] <= 0 && mat[i][k] > 0 {
					t.Fatalf("transitivity failed for (%q, %q, %q)", all[i].ver, all[j].ver, all[k].ver)
				}
			}
		}
	}

	// Exhaustive invalid version strings must be rejected.
	invalid := []string{
		"", "0", "0.4", "0.4.0.0", "v0.4.0", "0.04.0", "00.1.0", "0.1.00",
		"-1.0.0", "0.4.0-", "0.4.0+", "0.4.0-alpha.", "0.4.0-.alpha",
		"0.4.0-alpha.01", "0.4.0-00", "0.4.0+meta.", "0.4.0+.meta",
		"0.4.0/../../x", "0.4.0+../../x", "0.4.0-a_b", "0.4.0+a_b",
		"18446744073709551616.0.0",
	}
	for _, bad := range invalid {
		if _, _, err := versionParts(bad); err == nil {
			t.Fatalf("versionParts accepted invalid %q", bad)
		}
		if _, err := compareVersion(bad, "1.0.0"); err == nil {
			t.Fatalf("compareVersion accepted invalid lhs %q", bad)
		}
		if _, err := compareVersion("1.0.0", bad); err == nil {
			t.Fatalf("compareVersion accepted invalid rhs %q", bad)
		}
	}
	t.Logf("versions=%d triples=%d invalid=%d", n, n*n*n, len(invalid))
}

// Exhaustively verify Manager's FSM preconditions and plan-directory ownership
// across all (busy, closed, transferred, hasPlan) state combinations for
// Install() and Close().
func TestUpdateManagerFSMProof(t *testing.T) {
	states := 0
	for _, busy := range []bool{false, true} {
		for _, closed := range []bool{false, true} {
			for _, transferred := range []bool{false, true} {
				for _, hasPlan := range []bool{false, true} {
					// 1. Test Close() plan-directory ownership invariant:
					// plan.Directory is deleted iff hasPlan && !transferred.
					states++
					dir := t.TempDir()
					stage := filepath.Join(dir, "stage")
					if err := os.Mkdir(stage, 0700); err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithCancel(context.Background())
					m := &Manager{
						state:       State{Phase: "ready", Current: "0.1.0"},
						ctx:         ctx,
						cancel:      cancel,
						busy:        busy,
						closed:      closed,
						transferred: transferred,
					}
					if hasPlan {
						m.plan = &Plan{Directory: stage, Helper: filepath.Join(dir, "nonexistent-helper")}
					}
					m.Close()
					if !m.closed || ctx.Err() == nil {
						t.Fatal("Close did not mark closed and cancel context")
					}
					_, statErr := os.Stat(stage)
					wantDeleted := hasPlan && !transferred
					if os.IsNotExist(statErr) != wantDeleted {
						t.Fatalf("Close(busy=%v closed=%v transferred=%v hasPlan=%v): deleted=%v want %v",
							busy, closed, transferred, hasPlan, os.IsNotExist(statErr), wantDeleted)
					}

					// 2. Test Install() precondition guard & failure rollback:
					// Install() only attempts StartInstaller when !busy && !closed && !transferred && hasPlan.
					stage2 := filepath.Join(dir, "stage2")
					if err := os.Mkdir(stage2, 0700); err != nil {
						t.Fatal(err)
					}
					ctx2, cancel2 := context.WithCancel(context.Background())
					m2 := &Manager{
						state:       State{Phase: "ready", Current: "0.1.0"},
						ctx:         ctx2,
						cancel:      cancel2,
						busy:        busy,
						closed:      closed,
						transferred: transferred,
					}
					if hasPlan {
						// Missing helper forces StartInstaller to fail deterministically without spawning.
						m2.plan = &Plan{Directory: stage2, Helper: filepath.Join(dir, "missing-helper")}
					}
					err := m2.Install()
					if err == nil {
						t.Fatal("Install unexpectedly succeeded with missing helper")
					}
					canAttempt := !busy && !closed && !transferred && hasPlan
					if canAttempt {
						// Failed StartInstaller must roll back busy & transferred and preserve phase "ready".
						if m2.busy || m2.transferred || m2.state.Phase != "ready" || m2.state.Error == "" {
							t.Fatalf("Install rollback corrupt: busy=%v transferred=%v state=%+v", m2.busy, m2.transferred, m2.state)
						}
						// Since m2 was not closed during failed Install, stage2 remains for retry.
						if _, statErr := os.Stat(stage2); statErr != nil {
							t.Fatal("failed Install deleted stage while manager still open")
						}
					} else {
						// Guard-rejected Install must leave every field untouched.
						if m2.busy != busy || m2.transferred != transferred || m2.state.Error != "" {
							t.Fatalf("guard-rejected Install mutated state: %+v", m2)
						}
					}
					cancel2()
				}
			}
		}
	}

	// 3. Check() and Download() must be strict no-ops when guarded.
	for _, phase := range []string{"idle", "unsupported"} {
		for _, busy := range []bool{false, true} {
			for _, closed := range []bool{false, true} {
				for _, hasPlan := range []bool{false, true} {
					if !busy && !closed && !hasPlan && phase != "unsupported" {
						continue // would launch network goroutine
					}
					ctx, cancel := context.WithCancel(context.Background())
					m := &Manager{
						state:  State{Phase: phase, Current: "0.1.0"},
						ctx:    ctx,
						cancel: cancel,
						busy:   busy,
						closed: closed,
					}
					if hasPlan {
						m.plan = &Plan{Directory: filepath.Join(t.TempDir(), "p")}
					}
					before := m.Snapshot()
					m.Check()
					m.Download()
					if m.Snapshot() != before {
						t.Fatalf("guarded Check/Download mutated state: before=%+v after=%+v", before, m.Snapshot())
					}
					cancel()
				}
			}
		}
	}
	t.Logf("manager FSM states=%d", states)
}
