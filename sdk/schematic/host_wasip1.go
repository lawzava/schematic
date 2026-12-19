//go:build wasip1

package schematic

import (
	"errors"
	"unsafe"
)

// The platform provides these only for the edges the logic block has. An
// import that the platform does not provide stops the module at start.

//go:wasmimport schematic call_data
func callData(req unsafe.Pointer, n uint32) int32

//go:wasmimport schematic call_logic
func callLogic(req unsafe.Pointer, n uint32) int32

//go:wasmimport schematic call_outbound
func callOutbound(req unsafe.Pointer, n uint32) int32

//go:wasmimport schematic take
func take(dst unsafe.Pointer)

// invokeData and invokeLogic each reference only their own import, so a node
// that never calls a logic block does not import call_logic.
func invokeData(req []byte) ([]byte, error) {
	if len(req) == 0 {
		return nil, errors.New("schematic: empty request")
	}
	return finish(callData(unsafe.Pointer(&req[0]), uint32(len(req))))
}

func invokeLogic(req []byte) ([]byte, error) {
	if len(req) == 0 {
		return nil, errors.New("schematic: empty request")
	}
	return finish(callLogic(unsafe.Pointer(&req[0]), uint32(len(req))))
}

func invokeOutbound(req []byte) ([]byte, error) {
	if len(req) == 0 {
		return nil, errors.New("schematic: empty request")
	}
	return finish(callOutbound(unsafe.Pointer(&req[0]), uint32(len(req))))
}

// finish collects the answer. The host answers a call with the size of the
// result, negative for an error text, and then hands the bytes over with take.
func finish(n int32) ([]byte, error) {
	size := n
	if n < 0 {
		size = -n
	}
	buf := make([]byte, size)
	if size > 0 {
		take(unsafe.Pointer(&buf[0]))
	}
	if n < 0 {
		return nil, errors.New(string(buf))
	}
	return buf, nil
}
