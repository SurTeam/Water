package gobuild

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacOSBundleTCCMetadataAndSigningConsistency(t *testing.T) {
	root := filepath.Join("..", "..")
	requiredUsageKeys := []string{
		"NSAppleEventsUsageDescription",
		"NSCameraUsageDescription",
		"NSDesktopFolderUsageDescription",
		"NSDocumentsFolderUsageDescription",
		"NSDownloadsFolderUsageDescription",
		"NSLocalNetworkUsageDescription",
		"NSMicrophoneUsageDescription",
		"NSNetworkVolumesUsageDescription",
		"NSRemovableVolumesUsageDescription",
	}
	for _, rel := range []string{"assets/macos/Info.plist", "assets/macos/Info.plist.template"} {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(data)
		for _, key := range requiredUsageKeys {
			if !strings.Contains(text, "<key>"+key+"</key>") {
				t.Errorf("%s missing required TCC usage description %s", rel, key)
			}
		}
		// Terminals are custom text-input clients, so macOS must not offer
		// one-time-code AutoFill unless a field opts in with a content type.
		const autoFillKey = "<key>NSAutoFillRequiresTextContentTypeForOneTimeCodeOnMac</key>"
		if !strings.Contains(text, autoFillKey+"\n    <true/>") {
			t.Errorf("%s must set %s to true", rel, autoFillKey)
		}
	}

	entitlements, err := os.ReadFile(filepath.Join(root, "assets/macos/entitlements.plist"))
	if err != nil {
		t.Fatalf("read entitlements.plist: %v", err)
	}
	entText := string(entitlements)
	requiredEntitlements := []string{
		"com.apple.security.automation.apple-events",
		"com.apple.security.device.audio-input",
		"com.apple.security.device.camera",
		"com.apple.security.personal-information.addressbook",
		"com.apple.security.personal-information.calendars",
		"com.apple.security.personal-information.location",
		"com.apple.security.personal-information.photos-library",
	}
	for _, key := range requiredEntitlements {
		if !strings.Contains(entText, "<key>"+key+"</key>") {
			t.Errorf("entitlements.plist missing %s", key)
		}
	}

	// Both local build script and signing-only workflow must sign detached
	// server/PTY helpers with the app bundle identifier and entitlements so
	// disclaimed PTY supervisors match the app entry in macOS System Settings.
	for _, rel := range []string{"scripts/build-go-macos-app.sh", ".github/workflows/macos-signed.yml"} {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(data)
		if !strings.Contains(text, "--identifier") || !strings.Contains(text, "--entitlements") {
			t.Errorf("%s must pass --identifier and --entitlements when signing nested helpers", rel)
		}
		for _, key := range requiredEntitlements {
			if rel == ".github/workflows/macos-signed.yml" && !strings.Contains(text, key) {
				t.Errorf("%s missing entitlement %s", rel, key)
			}
		}
	}
}
