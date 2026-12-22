//go:build formal

package goui

import (
	"testing"

	"github.com/SurTeam/Water/scripts/formal/frameproof"
)

func TestPasteFormalProof(t *testing.T) { frameproof.Paste(t) }
