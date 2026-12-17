//go:build windows && (386 || amd64)

package mf

import (
	"fmt"
	"unsafe"
)

// IMFDXGIDeviceManager vtable slot (IUnknown 0-2, then GetDevice, Lock,
// Unlock, OpenDeviceHandle, ResetDevice, CloseDeviceHandle...):
// ResetDevice = 7 (mfobjects.h; the hw-mft-lab pinned value).
const managerSlotResetDevice = 7

// DXGIDeviceManager wraps an IMFDXGIDeviceManager bound to a D3D11 device:
// the MFT_MESSAGE_SET_D3D_MANAGER handshake object for D3D-aware encoder
// MFTs.
type DXGIDeviceManager struct{ p unsafe.Pointer }

// NewDXGIDeviceManager creates the manager and binds dev
// (MFCreateDXGIDeviceManager + ResetDevice). dev is a raw ID3D11Device
// pointer (IUnknown). Returns an error when either call fails; the manager
// is released internally on a ResetDevice failure.
func NewDXGIDeviceManager(dev unsafe.Pointer) (*DXGIDeviceManager, error) {
	var token uint32
	var p unsafe.Pointer
	r, _, _ := procMFCreateDXGIDeviceManager.Call(
		uintptr(unsafe.Pointer(&token)),
		uintptr(unsafe.Pointer(&p)))
	if r != 0 || p == nil {
		return nil, fmt.Errorf("MFCreateDXGIDeviceManager: hr=0x%08x", r)
	}
	m := &DXGIDeviceManager{p: p}
	if rr := callSlot(p, managerSlotResetDevice, uintptr(dev), uintptr(token)); rr != 0 {
		m.Release()
		return nil, fmt.Errorf("ResetDevice: hr=0x%08x", rr)
	}
	return m, nil
}

// Release releases the manager.
func (m *DXGIDeviceManager) Release() { Release(m.p) }

// Raw returns the underlying IMFDXGIDeviceManager pointer — the param for
// MFT_MESSAGE_SET_D3D_MANAGER.
func (m *DXGIDeviceManager) Raw() unsafe.Pointer { return m.p }
