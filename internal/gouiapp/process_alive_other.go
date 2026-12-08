//go:build !unix

package gouiapp

func localProcessAlive(int) bool { return false }
