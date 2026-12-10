package main

import (
	"os"

	"github.com/SurTeam/Water/internal/goservercmd"
)

func main() {
	goservercmd.Run(os.Args[1:], false)
}
