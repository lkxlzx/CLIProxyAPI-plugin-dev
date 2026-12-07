package shared

import (
	"encoding/json"
	"fmt"
	"sync"
)

// HostCallFn is the host RPC callback injected by the plugin ABI layer:
// method + request bytes → envelope bytes. The ABI layer owns the C bridge.
type HostCallFn func(method string, request []byte) ([]byte, error)

var (
	injectedHostCall HostCallFn
	hostCallMu       sync.Mutex
	streamCallMu     sync.Mutex // dedicated to host.stream.* (high-frequency frames)
)

// InjectHost wires the host RPC callback (call once at init).
func InjectHost(fn HostCallFn) { injectedHostCall = fn }

// HostCall runs one host RPC, serialised (the C host callback must be globally
// serialised).
func HostCall(method string, request []byte) ([]byte, error) {
	if injectedHostCall == nil {
		return nil, fmt.Errorf("host API unavailable")
	}
	hostCallMu.Lock()
	defer hostCallMu.Unlock()
	return injectedHostCall(method, request)
}

// HostCallStream runs a host.stream.* RPC (emit/close) on a DEDICATED mutex so
// per-frame stream traffic does not queue behind (and block) ordinary host RPCs
// like host.auth.list — and vice-versa. Two locks, two independent serial lanes.
// V3 #4.
func HostCallStream(method string, request []byte) ([]byte, error) {
	if injectedHostCall == nil {
		return nil, fmt.Errorf("host API unavailable")
	}
	streamCallMu.Lock()
	defer streamCallMu.Unlock()
	return injectedHostCall(method, request)
}

// MustJSON marshals v, ignoring error (v is always marshalable here).
func MustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
