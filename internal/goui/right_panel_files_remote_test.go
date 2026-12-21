package goui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/SurTeam/Water/internal/goserver"
	"github.com/google/uuid"
)

func TestRightFilesAndPreviewOverSessionRPC(t *testing.T) {
	sock := filepath.Join("/tmp", "water-remote-files-"+uuid.NewString()+".sock")
	srv := goserver.NewWithConfig(sock, goconfig.Default())
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	t.Cleanup(func() { _ = srv.Close(); <-served; _ = os.Remove(sock + ".lock") })

	client := goclient.New(sock)
	var sess *goclient.Session
	var err error
	startDeadline := time.Now().Add(3 * time.Second)
	for {
		sess, err = client.OpenSession()
		if err == nil {
			break
		}
		if time.Now().After(startDeadline) {
			t.Fatalf("open session failed: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer func() { _ = sess.Close() }()

	rootDir := t.TempDir()
	subDir := filepath.Join(rootDir, "docs")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	mdPath := filepath.Join(rootDir, "README.md")
	if err := os.WriteFile(mdPath, []byte("# Remote Readme\nhello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, ".env"), []byte("TOKEN=1"), 0644); err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(subDir, "shot.png")
	{
		img := image.NewRGBA(image.Rect(0, 0, 12, 8))
		img.Set(0, 0, color.RGBA{R: 255, A: 255})
		f, err := os.Create(imgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}

	model := gomodel.New()
	wsID := model.CreateWorkspace("remote-ws")
	_, _, err = model.CreateTab(wsID, "shell", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := model.SetWorkspaceDefaultCWD(wsID, rootDir); err != nil {
		t.Fatal(err)
	}

	view := NewWorkspaceClientWithConnection(sess, nil, goconfig.Default(), "")
	view.state = model.Dump()

	w := &EbitengineWindow{scale: 1, views: map[*WorkspaceClient]*nativeView{}}
	defer w.closeAllChatSessions()

	st := w.ensureRightFilesForClient(view, rootDir)

	// Wait for async fs.list to populate entries over session RPC (hidden .env excluded by default).
	deadline := time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		n := len(st.entries)
		loading := st.dirLoading
		errMsg := st.dirError
		st.mu.Unlock()
		if !loading && n == 2 {
			break
		}
		if errMsg != "" {
			t.Fatalf("unexpected remote dir error: %s", errMsg)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for remote fs.list entries (loading=%v, count=%d)", loading, n)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Toggling hidden files reveals .env over remote fs.list, and toggling again hides it.
	w.handleFileEntryClick(view, "__toggle_hidden__")
	deadline = time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		n := len(st.entries)
		loading := st.dirLoading
		hasEnv := false
		for _, ent := range st.entries {
			if ent.name == ".env" {
				hasEnv = true
			}
		}
		st.mu.Unlock()
		if !loading && n == 3 && hasEnv {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for hidden .env after toggle (loading=%v, count=%d, hasEnv=%v)", loading, n, hasEnv)
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.handleFileEntryClick(view, "__toggle_hidden__")
	deadline = time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		n := len(st.entries)
		loading := st.dirLoading
		st.mu.Unlock()
		if !loading && n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for hidden .env to be hidden again (loading=%v, count=%d)", loading, n)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Clicking README.md previews markdown over fs.stat + fs.read.
	w.handleFileEntryClick(view, mdPath)
	deadline = time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		loading := st.previewLoading
		kind := st.previewKind
		content := st.previewContent
		errMsg := st.previewError
		st.mu.Unlock()
		if !loading && kind == previewKindMarkdown && strings.Contains(content, "Remote Readme") {
			break
		}
		if !loading && errMsg != "" {
			t.Fatalf("unexpected remote preview error: %s", errMsg)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for remote markdown preview (loading=%v, kind=%v)", loading, kind)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Updating README.md is detected by checkForUpdates over fs.stat.
	if err := os.WriteFile(mdPath, []byte("# Remote Readme\nupdated"), 0644); err != nil {
		t.Fatal(err)
	}
	if !st.checkForUpdates(nil) {
		t.Fatal("expected checkForUpdates to detect modified remote file")
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		loading := st.previewLoading
		content := st.previewContent
		st.mu.Unlock()
		if !loading && strings.Contains(content, "updated") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for updated remote markdown preview, got %q", content)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Navigating into docs/ and previewing shot.png works over session RPC.
	w.handleFileEntryClick(view, subDir)
	deadline = time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		loading := st.dirLoading
		cur := st.currentDir
		n := len(st.entries)
		st.mu.Unlock()
		if !loading && cur == subDir && n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for remote subdirectory listing (loading=%v, cur=%q, n=%d)", loading, cur, n)
		}
		time.Sleep(10 * time.Millisecond)
	}

	w.handleFileEntryClick(view, imgPath)
	deadline = time.Now().Add(3 * time.Second)
	for {
		st.mu.Lock()
		loading := st.previewLoading
		kind := st.previewKind
		pages := len(st.previewPages)
		errMsg := st.previewError
		st.mu.Unlock()
		if !loading && kind == previewKindImage && pages == 1 {
			break
		}
		if !loading && errMsg != "" {
			t.Fatalf("unexpected remote image preview error: %s", errMsg)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for remote image preview (loading=%v, kind=%v, pages=%d)", loading, kind, pages)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Transient directory error on an empty remote directory should clear on next checkForUpdates.
	emptyDir := t.TempDir()
	st.mu.Lock()
	st.rootDir = emptyDir
	st.currentDir = emptyDir
	st.dirDigest = ""
	st.dirError = "temporary rpc timeout"
	st.dirLoading = false
	st.entries = nil
	st.mu.Unlock()
	if !st.checkForUpdates(nil) {
		t.Fatal("expected checkForUpdates to clear transient dirError on empty remote directory")
	}
	st.mu.Lock()
	gotErr := st.dirError
	st.mu.Unlock()
	if gotErr != "" {
		t.Fatalf("expected dirError cleared, got %q", gotErr)
	}
}
