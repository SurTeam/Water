package goclient

import (
	"path/filepath"
	"testing"

	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
)

func TestWindowStateAndRecoveryWindowRoundTrip(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	windowPath := WindowStatePath(configPath, "dev")

	// Multi-monitor negative coordinates are valid; zero/negative dimensions are rejected.
	invalid := gomodel.RecoveryWindow{X: 100, Y: 100, Width: 0, Height: 600}
	if err := SaveWindowState(windowPath, "dev", invalid, true); err == nil {
		t.Fatal("expected zero-width window state to fail validation")
	}

	want := gomodel.RecoveryWindow{X: -1200, Y: 140, Width: 1280, Height: 820, Maximized: false}
	if err := SaveWindowState(windowPath, "dev", want, true); err != nil {
		t.Fatalf("SaveWindowState failed: %v", err)
	}

	got, err := ConsumePendingWindowState(windowPath, "dev")
	if err != nil {
		t.Fatalf("ConsumePendingWindowState failed: %v", err)
	}
	if got == nil || *got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// Second consume must be a no-op once pending is cleared.
	again, err := ConsumePendingWindowState(windowPath, "dev")
	if err != nil {
		t.Fatalf("second ConsumePendingWindowState failed: %v", err)
	}
	if again != nil {
		t.Fatalf("expected nil on second consume, got %+v", again)
	}

	// Pending recovery artifact window fallback works and validates cleanly.
	recPath := RecoveryPath(configPath, "dev", "local:/tmp/water.sock")
	artifact := RecoveryArtifact{
		Variant:  "dev",
		Endpoint: "local:/tmp/water.sock",
		Pending:  true,
		Layout: gomodel.RecoveryLayout{
			Schema:         gomodel.RecoverySchema,
			ID:             uuid.New(),
			SourceInstance: "inst-1",
			Window:         &want,
			Workspaces:     []gomodel.RecoveryWorkspace{},
		},
	}
	if err := SaveRecovery(recPath, artifact); err != nil {
		t.Fatalf("SaveRecovery with window failed: %v", err)
	}
	fromRec := LoadSavedWindowFromRecovery(recPath, "dev", "local:/tmp/water.sock")
	if fromRec == nil || *fromRec != want {
		t.Fatalf("LoadSavedWindowFromRecovery got %+v, want %+v", fromRec, want)
	}
}
