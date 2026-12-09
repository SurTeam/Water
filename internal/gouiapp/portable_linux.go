//go:build cgo

package gouiapp

/*
#include <stdlib.h>
*/
import "C"

import (
	"os"
	"path/filepath"
	"unsafe"
)

func init() {
	executable, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(executable)
	if _, err := os.Stat(filepath.Join(dir, ".portable")); err != nil {
		return
	}
	// Set Mesa's search path in libc only. Go's environment, used to launch
	// other applications and the server, retains the caller's original values.
	key := C.CString("LIBGL_DRIVERS_PATH")
	value := C.CString(filepath.Join(dir, "lib", "dri"))
	C.setenv(key, value, 1)
	C.free(unsafe.Pointer(key))
	C.free(unsafe.Pointer(value))
}
