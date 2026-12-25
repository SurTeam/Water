package gouiapp

import (
	"path/filepath"
	"testing"
)

func TestIsIsolatedTestLaunch(t *testing.T) {
	prev := testUnfocusedStartup
	defer func() { testUnfocusedStartup = prev }()

	t.Setenv("WATER_TEST_INSTANCE", "")
	testUnfocusedStartup = false
	if isIsolatedTestLaunch() {
		t.Fatal("expected non-test launch when neither WATER_TEST_INSTANCE nor testUnfocusedStartup is set")
	}

	t.Setenv("WATER_TEST_INSTANCE", "smoke-1")
	if !isIsolatedTestLaunch() {
		t.Fatal("expected isolated test launch when WATER_TEST_INSTANCE is set")
	}

	t.Setenv("WATER_TEST_INSTANCE", "")
	testUnfocusedStartup = true
	if !isIsolatedTestLaunch() {
		t.Fatal("expected isolated test launch when testUnfocusedStartup is true")
	}
}

func TestRequestExistingGUINewWindowFailsCleanlyWithoutServer(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing.sock")
	if err := requestExistingGUINewWindow(socket); err == nil {
		t.Fatalf("expected error when no server is listening at %s", socket)
	}
}

func TestShouldDetachFromTerminalFalseForNonTTY(t *testing.T) {
	// Under go test (pipes/non-TTY), shouldDetachFromTerminal must be false
	// even though ppid != 1, so LaunchServices / open -a / goupdate never
	// double-spawn a detached child process.
	if shouldDetachFromTerminal() {
		t.Fatal("expected shouldDetachFromTerminal() to be false when stdio is not a TTY")
	}
}
