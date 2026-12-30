package goserver

import (
	"github.com/SurTeam/Water/internal/goplatform"
	"net"
)

func listenOwnedSocket(path string) (net.Listener, func(), error) {
	return goplatform.ListenOwnedSocket(path)
}
