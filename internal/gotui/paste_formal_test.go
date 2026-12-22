//go:build formal

package gotui

import (
	"testing"

	"github.com/SurTeam/Water/scripts/formal/frameproof"
)

func TestPasteFormalProof(t *testing.T) { frameproof.TuiPaste(t) }
