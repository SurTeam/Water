//go:build formal

package goconfig

import (
	"testing"

	"github.com/SurTeam/Water/scripts/formal/frameproof"
)

func TestConfigProof(t *testing.T) { frameproof.ConfigNormalize(t) }
