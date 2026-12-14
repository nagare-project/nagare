//go:build cgo

package mobile

/*
#include <stdlib.h>
*/
import "C"
import "unsafe"

//export nagare_mobile_start
func nagare_mobile_start(configJSON *C.char) *C.char {
	var raw string
	if configJSON != nil {
		raw = C.GoString(configJSON)
	}
	return C.CString(cabiDispatchStart(raw))
}

//export nagare_mobile_suspend
func nagare_mobile_suspend() *C.char {
	return C.CString(cabiDispatchSuspend())
}

//export nagare_mobile_resume
func nagare_mobile_resume() *C.char {
	return C.CString(cabiDispatchResume())
}

//export nagare_mobile_stop
func nagare_mobile_stop() *C.char {
	return C.CString(cabiDispatchStop())
}

//export nagare_mobile_status
func nagare_mobile_status() *C.char {
	return C.CString(cabiDispatchStatus())
}

//export nagare_mobile_free_string
func nagare_mobile_free_string(s *C.char) {
	if s != nil {
		C.free(unsafe.Pointer(s))
	}
}
