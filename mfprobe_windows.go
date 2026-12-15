//go:build windows && (386 || amd64)

package goencode

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/shinkar94/goencode/internal/mf"
)

var (
	mfplat        = windows.NewLazySystemDLL("mfplat.dll")
	procMFTEnumEx = mfplat.NewProc("MFTEnumEx")
	ole32         = windows.NewLazySystemDLL("ole32.dll")
	procCoInit    = ole32.NewProc("CoInitializeEx")
	combase       = windows.NewLazySystemDLL("combase.dll")
	procCoCI      = combase.NewProc("CoCreateInstance")
)

// GUIDs from mfobjects.h.
var (
	guidMediaTypeVideo  = guidFromParts(0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71})
	guidVideoFormatNV12 = guidFromParts(0x3231564E, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}) // 'NV12'
	guidVideoFormatH264 = guidFromParts(0x34363248, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}) // 'H264'
)

// Known CLSID of the Microsoft H.264 Encoder MFT.
var clsidMicrosoftH264EncoderMFT = guidFromParts(0x6CA50344, 0x051A, 0x4DED, [8]byte{0x97, 0x79, 0xA4, 0x33, 0x05, 0x16, 0x5E, 0x35})

var iidIUnknown = guidFromParts(0x00000000, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46})

// MFT_ENUM_FLAG values (mfobjects.h).
const (
	mftEnumFlagSyncMFT       = 0x00000001
	mftEnumFlagAsyncMFT      = 0x00000002
	mftEnumFlagHardware      = 0x00000004
	mftEnumFlagLocalMFT      = 0x00000010
	mftEnumFlagSortAndFilter = 0x00000040
)

type mftRegisterTypeInfo struct {
	guidMajorType windows.GUID
	guidSubtype   windows.GUID
}

func guidFromParts(data1 uint32, data2, data3 uint16, data4 [8]byte) windows.GUID {
	return windows.GUID{Data1: data1, Data2: data2, Data3: data3, Data4: data4}
}

var (
	comInitOnce sync.Once
	comInitOK   bool
)

func ensureCOM() {
	comInitOnce.Do(func() {
		hr, _, _ := procCoInit.Call(0, 0) // COINIT_MULTITHREADED
		// Success codes only: S_OK, S_FALSE (0x1 — "already initialized on
		// this thread", a success HRESULT that a != 0 check wrongly
		// rejects) and RPC_E_CHANGED_MODE (COM is initialized, just in the
		// other apartment model — good enough for probing).
		const (
			sOK             = 0x00000000
			sFalse          = 0x00000001
			rpcEChangedMode = 0x80010106
		)
		comInitOK = hr == sOK || hr == sFalse || hr == rpcEChangedMode
	})
}

// iUnknownVTable is the COM IUnknown vtable layout.
type iUnknownVTable struct {
	queryInterface uintptr
	addRef         uintptr
	release        uintptr
}

func releaseIUnknown(p unsafe.Pointer) {
	vtbl := (*iUnknownVTable)(*(*unsafe.Pointer)(p))
	syscall.SyscallN(vtbl.release, uintptr(p))
}

// countEncoders returns the number of registered H.264 encoder MFTs matching
// flags. Activations are released, the array CoTaskMemFree'd.
func countEncoders(flags uint32) (int, error) {
	in := mftRegisterTypeInfo{guidMajorType: guidMediaTypeVideo, guidSubtype: guidVideoFormatNV12}
	out := mftRegisterTypeInfo{guidMajorType: guidMediaTypeVideo, guidSubtype: guidVideoFormatH264}
	var activates unsafe.Pointer
	var count uint32
	// mf.CategoryVideoEncoder: the SDK MF_CATEGORY_VIDEO_ENCODER value,
	// shared with the encoder path (single source of truth).
	r := callMFTEnumEx(&mf.CategoryVideoEncoder, flags, &in, &out, &activates, &count)
	if r != 0 {
		return 0, fmt.Errorf("MFTEnumEx: hr=0x%08x", r)
	}
	if activates != nil && count > 0 {
		entries := unsafe.Slice((*unsafe.Pointer)(activates), int(count))
		for _, e := range entries {
			releaseIUnknown(e)
		}
		windows.CoTaskMemFree(activates)
	}
	return int(count), nil
}

// knownSoftwareEncoderActivatable instantiates the Microsoft H.264 encoder
// by its known CLSID — the fallback for machines where MFTEnumEx
// enumerates nothing (hardened corporate images).
func knownSoftwareEncoderActivatable() bool {
	ensureCOM()
	if !comInitOK {
		return false
	}
	var obj unsafe.Pointer
	r, _, _ := procCoCI.Call(
		uintptr(unsafe.Pointer(&clsidMicrosoftH264EncoderMFT)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIUnknown)),
		uintptr(unsafe.Pointer(&obj)),
	)
	if obj != nil {
		releaseIUnknown(obj)
	}
	return r == 0
}

// Probe reports which H.264 encoder MFT classes are registered. When
// MFTEnumEx enumerates nothing, the software probe falls back to activating
// the known encoder CLSID.
func Probe() ProbeResult {
	var r ProbeResult
	if n, err := countEncoders(mftEnumFlagHardware | mftEnumFlagSortAndFilter); err == nil {
		r.Hardware = n > 0
	}
	if n, err := countEncoders(mftEnumFlagSyncMFT | mftEnumFlagAsyncMFT | mftEnumFlagLocalMFT | mftEnumFlagSortAndFilter); err == nil && n > 0 {
		r.Software = true
	}
	if !r.Software && knownSoftwareEncoderActivatable() {
		r.Software = true
	}
	return r
}
