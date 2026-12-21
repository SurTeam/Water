package goserver

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SurTeam/Water/internal/goclient"
	"github.com/SurTeam/Water/internal/goconfig"
	"github.com/google/uuid"
)

func TestFSRPCListStatRead(t *testing.T) {
	sock := filepath.Join("/tmp", "water-fs-"+uuid.NewString()+".sock")
	s := NewWithConfig(sock, goconfig.Default())
	served := make(chan error, 1)
	go func() { served <- s.ListenAndServe() }()
	t.Cleanup(func() { _ = s.Close(); <-served; _ = os.Remove(sock + ".lock") })
	client := goclient.New(sock)
	deadline := time.Now().Add(3 * time.Second)
	for client.CallTimeout("ping", nil, nil, time.Second) != nil {
		if time.Now().After(deadline) {
			t.Fatal("server startup timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}

	root := t.TempDir()
	subDir := filepath.Join(root, "sub")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	helloPath := filepath.Join(root, "hello.md")
	content := []byte("# Hello Remote\n0123456789")
	if err := os.WriteFile(helloPath, content, 0644); err != nil {
		t.Fatal(err)
	}
	var listResp struct {
		Path    string        `json:"path"`
		Digest  string        `json:"digest"`
		Entries []fsListEntry `json:"entries"`
	}
	if err := client.CallTimeout("fs.list", map[string]any{"path": root}, &listResp, 3*time.Second); err != nil {
		t.Fatalf("fs.list failed: %v", err)
	}
	if len(listResp.Entries) != 2 || listResp.Entries[0].Name != "sub" || !listResp.Entries[0].IsDir || listResp.Entries[1].Name != "hello.md" || listResp.Entries[1].IsDir {
		t.Fatalf("unexpected fs.list entries: %+v", listResp.Entries)
	}
	if listResp.Digest == "" {
		t.Fatal("expected non-empty fs.list digest")
	}

	var statResp struct {
		IsDir  bool   `json:"is_dir"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	if err := client.CallTimeout("fs.stat", map[string]any{"path": helloPath, "include_hash": true}, &statResp, 3*time.Second); err != nil {
		t.Fatalf("fs.stat failed: %v", err)
	}
	sum := sha256.Sum256(content)
	if statResp.IsDir || statResp.Size != int64(len(content)) || statResp.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected fs.stat: %+v", statResp)
	}

	var readResp struct {
		Size       int64  `json:"size"`
		DataBase64 string `json:"data_base64"`
		Truncated  bool   `json:"truncated"`
	}
	if err := client.CallTimeout("fs.read", map[string]any{"path": helloPath, "offset": 0, "max_bytes": 10}, &readResp, 3*time.Second); err != nil {
		t.Fatalf("fs.read chunk 1 failed: %v", err)
	}
	if !readResp.Truncated || readResp.Size != int64(len(content)) {
		t.Fatalf("expected truncated chunk 1, got %+v", readResp)
	}
	part1, err := base64.StdEncoding.DecodeString(readResp.DataBase64)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CallTimeout("fs.read", map[string]any{"path": helloPath, "offset": 10, "max_bytes": 64}, &readResp, 3*time.Second); err != nil {
		t.Fatalf("fs.read chunk 2 failed: %v", err)
	}
	if readResp.Truncated {
		t.Fatalf("expected final chunk not truncated, got %+v", readResp)
	}
	part2, err := base64.StdEncoding.DecodeString(readResp.DataBase64)
	if err != nil {
		t.Fatal(err)
	}
	if string(append(part1, part2...)) != string(content) {
		t.Fatalf("reconstructed content = %q, want %q", string(append(part1, part2...)), string(content))
	}

	if err := client.CallTimeout("fs.list", map[string]any{"path": "relative/path"}, &listResp, 3*time.Second); err == nil {
		t.Fatal("expected relative path rejected by fs.list")
	}
}
