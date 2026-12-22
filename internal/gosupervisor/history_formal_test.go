//go:build formal

package gosupervisor

import (
	"testing"

	"github.com/SurTeam/Water/scripts/formal/frameproof"
)

func TestHistoryProof(t *testing.T) { frameproof.History(t) }
