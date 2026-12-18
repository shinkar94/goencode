//go:build windows && amd64

// Package d3d wraps the minimal DXGI/D3D11 syscall surface the hardware
// encoder backend needs: the adapter inventory (CreateDXGIFactory1 /
// EnumAdapters1 / GetDesc1), D3D11 device creation on a chosen adapter and
// the device-removed reason. Ported from the proven hw-mft-lab discipline
// (bench/hw-mft-lab/d3d.go). No cgo.
package d3d

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modDXGI                = windows.NewLazySystemDLL("dxgi.dll")
	procCreateDXGIFactory1 = modDXGI.NewProc("CreateDXGIFactory1")
	modD3D11               = windows.NewLazySystemDLL("d3d11.dll")
	procD3D11CreateDevice  = modD3D11.NewProc("D3D11CreateDevice")
)

// IIDs (dxgi.h / d3d11.h).
var (
	iidIDXGIFactory1 = guid(0x770AAE78, 0xF26F, 0x4DBA, [8]byte{0xA8, 0x29, 0x25, 0x3C, 0x83, 0xD1, 0xB3, 0x87})
)

// DXGI/D3D11 vtable slots (SDK declaration order; hw-mft-lab pinned).
const (
	factorySlotEnumAdapters1 = 12 // IDXGIFactory1
	adapterSlotEnumOutputs   = 7  // IDXGIAdapter1 (shared with IDXGIAdapter)
	adapterSlotGetDesc1      = 10 // IDXGIAdapter1
	outputSlotGetDesc        = 7  // IDXGIOutput
	devSlotGetDeviceRemoved  = 39 // ID3D11Device::GetDeviceRemovedReason
)

// adapterFlagSoftware is DXGI_ADAPTER_FLAG_SOFTWARE (dxgi.h).
const adapterFlagSoftware = 2

func guid(data1 uint32, data2, data3 uint16, data4 [8]byte) windows.GUID {
	return windows.GUID{Data1: data1, Data2: data2, Data3: data3, Data4: data4}
}

// LUID is a locally unique identifier (DXGI_ADAPTER_DESC1.AdapterLuid);
// Uint64 packs it the way MFT_ENUM_ADAPTER_LUID attribute values do.
type LUID struct{ Low, High uint32 }

// Uint64 packs the LUID into one 64-bit value (high<<32 | low).
func (l LUID) Uint64() uint64 { return uint64(l.High)<<32 | uint64(l.Low) }

// Adapter is one DXGI adapter inventory entry.
type Adapter struct {
	Description string
	VendorID    uint32
	DeviceID    uint32
	LUID        LUID
	IsSoftware  bool
	// Primary marks the adapter owning the first desktop-attached output.
	Primary bool
}

// dxgiAdapterDesc1 is DXGI_ADAPTER_DESC1 (dxgi.h).
type dxgiAdapterDesc1 struct {
	description           [128]uint16
	vendorID              uint32
	deviceID              uint32
	subSysID              uint32
	revision              uint32
	dedicatedVideoMemory  uintptr
	dedicatedSystemMemory uintptr
	sharedSystemMemory    uintptr
	adapterLUID           LUID
	flags                 uint32
}

// dxgiOutputDesc is DXGI_OUTPUT_DESC (dxgi.h); only AttachedToDesktop is
// consumed.
type dxgiOutputDesc struct {
	deviceName        [32]uint16
	desktopCoords     [4]int32
	attachedToDesktop int32
	rotation          uint32
	monitor           uintptr
}

// call dispatches a COM vtable call, padded with four zero slots — the
// goencode internal/mf convention (harmless on amd64, the 386 quirk guard).
func call(p unsafe.Pointer, slot int, args ...uintptr) uintptr {
	all := append([]uintptr{uintptr(p)}, args...)
	all = append(all, 0, 0, 0, 0)
	r, _, _ := syscall.SyscallN(vtableEntry(p, slot), all...)
	return r
}

func vtableEntry(p unsafe.Pointer, slot int) uintptr {
	vtbl := *(*unsafe.Pointer)(p)
	return *(*uintptr)(unsafe.Pointer(uintptr(vtbl) + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

func release(p unsafe.Pointer) { call(p, 2) }

// Adapters enumerates the DXGI adapters (CreateDXGIFactory1 /
// EnumAdapters1) and marks the one owning the first desktop-attached
// output as Primary (hw-mft-lab enumerateAdapters discipline).
func Adapters() ([]Adapter, error) {
	var f unsafe.Pointer
	r, _, _ := procCreateDXGIFactory1.Call(
		uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&f)))
	if r != 0 || f == nil {
		return nil, fmt.Errorf("CreateDXGIFactory1: hr=0x%08x", r)
	}
	defer release(f)
	var out []Adapter
	for i := uint32(0); ; i++ {
		var adapter unsafe.Pointer
		if hr := call(f, factorySlotEnumAdapters1, uintptr(i), uintptr(unsafe.Pointer(&adapter))); hr != 0 || adapter == nil {
			break
		}
		var desc dxgiAdapterDesc1
		if hr := call(adapter, adapterSlotGetDesc1, uintptr(unsafe.Pointer(&desc))); hr != 0 {
			release(adapter)
			continue
		}
		a := Adapter{
			Description: windows.UTF16ToString(desc.description[:]),
			VendorID:    desc.vendorID,
			DeviceID:    desc.deviceID,
			LUID:        desc.adapterLUID,
			IsSoftware:  desc.flags&adapterFlagSoftware != 0,
		}
		for o := uint32(0); ; o++ {
			var output unsafe.Pointer
			if hr := call(adapter, adapterSlotEnumOutputs, uintptr(o), uintptr(unsafe.Pointer(&output))); hr != 0 || output == nil {
				break
			}
			var od dxgiOutputDesc
			if call(output, outputSlotGetDesc, uintptr(unsafe.Pointer(&od))) == 0 && od.attachedToDesktop != 0 {
				a.Primary = true
			}
			release(output)
			if a.Primary {
				break
			}
		}
		out = append(out, a)
		release(adapter)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no DXGI adapters enumerated")
	}
	return out, nil
}

// Device is a D3D11 device created on a specific adapter.
type Device struct {
	dev    unsafe.Pointer
	ctx    unsafe.Pointer
	luid   LUID
	desc   string
	vendor uint32
}

// Raw returns the underlying ID3D11Device pointer (IUnknown) — the object
// IMFDXGIDeviceManager::ResetDevice binds.
func (d *Device) Raw() unsafe.Pointer { return d.dev }

// LUID reports the adapter the device was created on.
func (d *Device) LUID() LUID { return d.luid }

// Description reports the adapter description.
func (d *Device) Description() string { return d.desc }

// VendorID reports the adapter PCI vendor ID.
func (d *Device) VendorID() uint32 { return d.vendor }

// NewDevice creates a D3D11 device (BGRA support, feature levels 11.1..10.0,
// D3D_DRIVER_TYPE_UNKNOWN as required with a non-null adapter) on the given
// adapter. a may be nil — the default adapter is then used.
func NewDevice(a *Adapter) (*Device, error) {
	var adapterArg uintptr
	var desc dxgiAdapterDesc1
	if a != nil {
		// Re-open the adapter by LUID to create the device on exactly the
		// matched adapter (a is an inventory copy, not a live COM object).
		ad, err := adapterByLUID(a.LUID)
		if err != nil {
			return nil, err
		}
		defer release(ad)
		if hr := call(ad, adapterSlotGetDesc1, uintptr(unsafe.Pointer(&desc))); hr != 0 {
			return nil, fmt.Errorf("GetDesc1: hr=0x%08x", hr)
		}
		adapterArg = uintptr(ad)
	}
	var dev, ctx unsafe.Pointer
	var featureLevel uint32
	levels := [4]uint32{0xB100, 0xB000, 0xA100, 0xA000} // D3D_FEATURE_LEVEL_11_1..10_0
	r, _, _ := procD3D11CreateDevice.Call(
		adapterArg,
		0, // D3D_DRIVER_TYPE_UNKNOWN (required with a non-null adapter)
		0,
		0x20, // D3D11_CREATE_DEVICE_BGRA_SUPPORT
		uintptr(unsafe.Pointer(&levels[0])),
		uintptr(len(levels)),
		7, // D3D11_SDK_VERSION
		uintptr(unsafe.Pointer(&dev)),
		uintptr(unsafe.Pointer(&featureLevel)),
		uintptr(unsafe.Pointer(&ctx)))
	if r != 0 || dev == nil {
		if ctx != nil {
			release(ctx)
		}
		return nil, fmt.Errorf("D3D11CreateDevice: hr=0x%08x", r)
	}
	return &Device{
		dev:    dev,
		ctx:    ctx,
		luid:   desc.adapterLUID,
		desc:   windows.UTF16ToString(desc.description[:]),
		vendor: desc.vendorID,
	}, nil
}

// adapterByLUID re-opens the live IDXGIAdapter1 for a LUID from an
// inventory copy.
func adapterByLUID(luid LUID) (unsafe.Pointer, error) {
	var f unsafe.Pointer
	r, _, _ := procCreateDXGIFactory1.Call(
		uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&f)))
	if r != 0 || f == nil {
		return nil, fmt.Errorf("CreateDXGIFactory1: hr=0x%08x", r)
	}
	defer release(f)
	for i := uint32(0); ; i++ {
		var adapter unsafe.Pointer
		if hr := call(f, factorySlotEnumAdapters1, uintptr(i), uintptr(unsafe.Pointer(&adapter))); hr != 0 || adapter == nil {
			break
		}
		var desc dxgiAdapterDesc1
		if call(adapter, adapterSlotGetDesc1, uintptr(unsafe.Pointer(&desc))) == 0 && desc.adapterLUID == luid {
			return adapter, nil
		}
		release(adapter)
	}
	return nil, fmt.Errorf("adapter LUID %08X-%08X not found", luid.High, luid.Low)
}

// Release releases the device and its immediate context (context first —
// the context holds an implicit reference to the device).
func (d *Device) Release() {
	if d.ctx != nil {
		release(d.ctx)
		d.ctx = nil
	}
	if d.dev != nil {
		release(d.dev)
		d.dev = nil
	}
}

// RemovedReason surfaces driver-level teardown after an unexpected GPU
// failure (ID3D11Device::GetDeviceRemovedReason, S_OK = 0 = device alive).
func (d *Device) RemovedReason() uint32 {
	if d == nil || d.dev == nil {
		return 0
	}
	return uint32(call(d.dev, devSlotGetDeviceRemoved))
}

// DeviceRemovedReason is RemovedReason for a RAW device pointer — the
// caller-owned device in the GPU zero-copy path (goencode holds the opaque
// pointer, not a Device wrapper, and must not release it). Slot 39
// (ID3D11Device::GetDeviceRemovedReason); 0 = device alive, nil dev = 0.
func DeviceRemovedReason(dev unsafe.Pointer) uint32 {
	if dev == nil {
		return 0
	}
	return uint32(call(dev, devSlotGetDeviceRemoved))
}
