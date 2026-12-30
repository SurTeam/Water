package gosupervisor

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestSupervisorSocketRefusesNonSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing")
	if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	s := NewServer()
	defer s.Close()
	if err := s.Listen(path); err == nil {
		t.Fatal("replaced non-socket file")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "preserve" {
		t.Fatalf("existing file lost: %q %v", data, err)
	}
}

func TestSupervisorSocketSingleOwnerAcrossRestarts(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "water-pty-own-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "pty.sock")
	for i := 0; i < 5; i++ {
		const starters = 8
		var wg sync.WaitGroup
		results := make(chan *Server, starters)
		for j := 0; j < starters; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s := NewServer()
				if err := s.Listen(path); err == nil {
					results <- s
				}
			}()
		}
		wg.Wait()
		close(results)
		var owners []*Server
		for s := range results {
			owners = append(owners, s)
		}
		if len(owners) != 1 {
			for _, s := range owners {
				_ = s.Close()
			}
			t.Fatalf("cycle %d: %d owners, want exactly one", i, len(owners))
		}
		client, err := Dial(path)
		if err != nil {
			_ = owners[0].Close()
			t.Fatalf("cycle %d has no reachable owner: %v", i, err)
		}
		_, err = client.List()
		_ = client.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := owners[0].Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cycle %d: owner socket remained: %v", i, err)
		}
	}
}
