// water-pty is the independently built local macOS PTY owner. It intentionally
// has no GUI, server model, product version or VCS dependencies so a rebuild
// of unrelated Water code cannot force a new PTY supervisor generation.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/SurTeam/Water/internal/godaemon"
)

func main() {
	role := flag.Bool("pty-supervisor", false, "run PTY supervisor")
	socket := flag.String("socket", "", "private supervisor endpoint")
	flag.Parse()
	if !*role || *socket == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "water-pty: expected --pty-supervisor --socket PATH")
		os.Exit(2)
	}
	if err := godaemon.RunSupervisor(*socket); err != nil {
		fmt.Fprintln(os.Stderr, "water-pty:", err)
		os.Exit(1)
	}
}
