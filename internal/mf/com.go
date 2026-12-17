//go:build windows && (386 || amd64)

package mf

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32   = windows.NewLazySystemDLL("ole32.dll")
	combase = windows.NewLazySystemDLL("combase.dll")
	mfplat  = windows.NewLazySystemDLL("mfplat.dll")

	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	procCoCreateInstance = combase.NewProc("CoCreateInstance")

	procMFStartup            = mfplat.NewProc("MFStartup")
	procMFShutdown           = mfplat.NewProc("MFShutdown")
	procMFTEnumEx            = mfplat.NewProc("MFTEnumEx")
	procMFCreateMediaType    = mfplat.NewProc("MFCreateMediaType")
	procMFCreateSample       = mfplat.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer = mfplat.NewProc("MFCreateMemoryBuffer")

	procMFCreateDXGIDeviceManager = mfplat.NewProc("MFCreateDXGIDeviceManager")
)

var (
	comOnce sync.Once
	comOK   bool
	mfOnce  sync.Once
	mfOK    bool
)

// EnsureCOM initializes COM (MTA) once per process.
func EnsureCOM() {
	comOnce.Do(func() {
		hr, _, _ := procCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
		// Success codes only: S_OK, S_FALSE (0x1 — "already initialized on
		// this thread", a success HRESULT that a != 0 check wrongly
		// rejects) and RPC_E_CHANGED_MODE (COM is initialized, just in the
		// other apartment model — good enough here; MFStartup decides).
		const (
			sOK             = 0x00000000
			sFalse          = 0x00000001
			rpcEChangedMode = 0x80010106
		)
		comOK = hr == sOK || hr == sFalse || hr == rpcEChangedMode
	})
}

// Startup initializes the Media Foundation platform (ref-counted by the OS;
// repeated calls are cheap). Uses MFSTARTUP_NOSOCKET — encoding needs no
// networking.
func Startup() {
	mfOnce.Do(func() {
		EnsureCOM()
		const mfVersion = 2<<16 | 0x70 // MF_SDK_VERSION 2, MF_API_VERSION 0x70
		hr, _, _ := procMFStartup.Call(mfVersion, 1)
		mfOK = hr == 0
	})
}

// Started reports whether the MF platform started successfully.
func Started() bool { Startup(); return mfOK }

// CoTaskMemFree frees a CoTaskMemAlloc'd buffer.
func CoTaskMemFree(p unsafe.Pointer) { procCoTaskMemFree.Call(uintptr(unsafe.Pointer(p))) }

// CoCreateInstance with CLSCTX_INPROC_SERVER; returns the raw object pointer
// (nil on failure).
func CoCreateInstance(clsid, iid *windows.GUID) (unsafe.Pointer, uintptr) {
	EnsureCOM()
	var obj unsafe.Pointer
	r, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(clsid)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&obj)),
	)
	if r != 0 && obj != nil {
		Release(obj)
		obj = nil
	}
	return obj, r
}

// vtableEntry reads the function pointer at the given vtable slot.
func vtableEntry(p unsafe.Pointer, slot int) uintptr {
	vtbl := *(*unsafe.Pointer)(p)
	return *(*uintptr)(unsafe.Pointer(uintptr(vtbl) + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

// CreateMemoryBuffer returns a new IMFMediaBuffer of cb bytes.

// Release calls IUnknown::Release.
func Release(p unsafe.Pointer) { callSlot(p, 2) }

// QueryInterface calls IUnknown::QueryInterface and returns the requested
// interface pointer (nil on failure) plus the HRESULT.
func QueryInterface(p unsafe.Pointer, iid *windows.GUID) (unsafe.Pointer, uintptr) {
	var out unsafe.Pointer
	r := callSlot(p, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if r != 0 {
		return nil, r
	}
	return out, 0
}

// ActivateObject calls IMFActivate::ActivateObject (slot 33 — after the
// 30 IMFAttributes methods): creates the MFT object for the given IID.
func ActivateObject(p unsafe.Pointer, iid *windows.GUID) (unsafe.Pointer, uintptr) {
	var obj unsafe.Pointer
	r := callSlot(p, 33, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&obj)))
	return obj, r
}

// CreateMediaType returns a new empty IMFMediaType object.
func CreateMediaType() (unsafe.Pointer, uintptr) {
	var mt unsafe.Pointer
	r, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&mt)))
	return mt, r
}

// CreateSample returns a new empty IMFSample object.
func CreateSample() (unsafe.Pointer, uintptr) {
	var s unsafe.Pointer
	r, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&s)))
	return s, r
}

// CreateMemoryBuffer returns a new IMFMediaBuffer of cb bytes.
func CreateMemoryBuffer(cb uint32) (unsafe.Pointer, uintptr) {
	var b unsafe.Pointer
	r, _, _ := procMFCreateMemoryBuffer.Call(uintptr(cb), uintptr(unsafe.Pointer(&b)))
	return b, r
}
