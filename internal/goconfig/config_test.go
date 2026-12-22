package goconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDefaultShellRespectsUserShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix login shell discovery; Windows native defaults covered separately")
	}
	for _, shell := range []string{"/bin/bash", "/usr/bin/fish", "/bin/zsh"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			t.Setenv("WATER_SHELL", "")
			t.Setenv("SHELL", shell)
			cfg := Default()
			if cfg.Shell.Program != shell {
				t.Fatalf("program=%q, want %q", cfg.Shell.Program, shell)
			}
			if shell != "/bin/zsh" && len(cfg.Shell.Args) != 0 {
				t.Fatalf("unexpected zsh args: %v", cfg.Shell.Args)
			}
		})
	}
}

func TestExplicitShellOverridesUserShell(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("WATER_SHELL", "/usr/bin/fish")
	if got := DefaultShellProgram(); got != "/usr/bin/fish" {
		t.Fatalf("WATER_SHELL override=%q", got)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"shell":{"program":"/bin/sh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Shell.Program != "/bin/sh" || len(cfg.Shell.Args) != 0 {
		t.Fatalf("configured shell override=%#v", cfg.Shell)
	}
}

func TestLoadKeepsDefaultsForPartialOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{
		"terminal":{"scrollback_lines":321,"default_columns":123},
		"shell":{"program":"/bin/sh","args":["-l"]},
		"features":{"selection":false}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Terminal.ScrollbackLines != 321 || cfg.Terminal.DefaultColumns != 123 {
		t.Fatalf("terminal overrides not applied: %#v", cfg.Terminal)
	}
	if cfg.Terminal.DefaultLines != DefaultLines || cfg.Terminal.FontSize != 16 {
		t.Fatalf("terminal defaults were lost: %#v", cfg.Terminal)
	}
	if cfg.Shell.Program != "/bin/sh" || len(cfg.Shell.Args) != 1 || cfg.Shell.Args[0] != "-l" {
		t.Fatalf("shell override not applied: %#v", cfg.Shell)
	}
	if cfg.Features.Selection {
		t.Fatal("selection override not applied")
	}
	if !cfg.Features.MouseReporting || !cfg.Features.BracketedPaste {
		t.Fatalf("feature defaults were lost: %#v", cfg.Features)
	}
	if !cfg.UI.SystemNotifications || cfg.UI.AgentLongRunNotificationSeconds != 600 || cfg.UI.ShellLongRunNotificationSeconds != 300 {
		t.Fatalf("notification defaults were lost: %#v", cfg.UI)
	}
}

func TestLoadWrappedOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"overrides":{"terminal":{"scrollback_lines":321}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Terminal.ScrollbackLines != 321 {
		t.Fatalf("wrapped override not applied: %d", cfg.Terminal.ScrollbackLines)
	}
	if cfg.Terminal.DefaultLines != DefaultLines || cfg.Terminal.FontSize != 16 {
		t.Fatal("wrapped override lost defaults")
	}
}

func TestLoadNotificationSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"ui":{"system_notifications":false,"agent_long_run_notification_seconds":1,"shell_long_run_notification_seconds":3}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI.SystemNotifications || cfg.UI.AgentLongRunNotificationSeconds != 1 || cfg.UI.ShellLongRunNotificationSeconds != 3 {
		t.Fatalf("notification settings did not load: %#v", cfg.UI)
	}
}

func TestSaveNotificationSettingsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := Default()
	cfg.UI.SystemNotifications = false
	cfg.UI.AgentLongRunNotificationSeconds = 1
	cfg.UI.ShellLongRunNotificationSeconds = 3
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UI.SystemNotifications || loaded.UI.AgentLongRunNotificationSeconds != 1 || loaded.UI.ShellLongRunNotificationSeconds != 3 {
		t.Fatalf("notification settings did not round-trip: %#v", loaded.UI)
	}
}

func TestChangingShellProgramRecomputesDefaultArgs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"shell":{"program":"/bin/sh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Shell.Program != "/bin/sh" {
		t.Fatalf("program=%q", cfg.Shell.Program)
	}
	if len(cfg.Shell.Args) != 0 {
		t.Fatalf("sh inherited stale args: %#v", cfg.Shell.Args)
	}
}
