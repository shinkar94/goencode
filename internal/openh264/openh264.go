//go:build windows && (386 || amd64)

// Package openh264 drives the Cisco openh264 2.4.0 Windows DLL — the
// bundled fallback H.264 encoder for machines without a usable Media
// Foundation encoder MFT. Pure syscalls, no cgo.
//
// The DLL exports flat C entry points (codec_api.h:545-586) that hand out
// an ISVCEncoder*: a plain C++ object whose first word is a vtable
// pointer, not a COM interface (no IUnknown slots). Every struct and slot
// below is cited against the v2.4.0 headers (codec_api.h, codec_app_def.h,
// codec_def.h) and re-checked at test time against pinned per-arch layout
// tables (structlayout_test.go); the lab measurements come from
// bench/openh264-lab. See assets/PROVENANCE.md for the DLL source.
package openh264

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// ISVCEncoder vtable slots, struct ISVCEncoderVtbl, codec_api.h:477-493.
// Not a COM vtable: no IUnknown slots, no EncodeFrameNoDelay (decoder-only,
// codec_api.h:508); SetOption (7) precedes GetOption (8). The C++ class
// also declares a virtual destructor after GetOption (codec_api.h:338;
// MSVC slot 9) — never called from Go: teardown goes through the
// WelsDestroySVCEncoder export (codec_api.h:552), which does `delete`.
const (
	vtInitialize          = 0 // codec_api.h:479
	vtInitializeExt       = 1 // codec_api.h:480
	vtGetDefaultParams    = 2 // codec_api.h:482
	vtUninitialize        = 3 // codec_api.h:484
	vtEncodeFrame         = 4 // codec_api.h:486
	vtEncodeParameterSets = 5 // codec_api.h:487
	vtForceIntraFrame     = 6 // codec_api.h:489
	vtSetOption           = 7 // codec_api.h:491
	vtGetOption           = 8 // codec_api.h:492
)

// CM_RETURN, codec_def.h:80-87.
const cmResultSuccess = 0 // codec_def.h:81

// EUsageType, codec_app_def.h:492-498.
const usageCameraVideoRealTime = 0 // CAMERA_VIDEO_REAL_TIME, codec_app_def.h:494

// RC_MODES, codec_app_def.h:268-275.
const rcBitrateMode = 1 // RC_BITRATE_MODE, codec_app_def.h:270

// EVideoFormatType, codec_def.h:43-63.
const videoFormatI420 = 23 // codec_def.h:56 (EncodeFrame rejects every other value)

// EVideoFrameType, codec_def.h:68-75.
const frameTypeIDR = 1 // videoFrameTypeIDR, codec_def.h:70

// ENCODER_OPTION, codec_app_def.h:106-146.
const (
	optDataFormat  = 0 // ENCODER_OPTION_DATAFORMAT, codec_app_def.h:107
	optIDRInterval = 1 // ENCODER_OPTION_IDR_INTERVAL, codec_app_def.h:108
)

const maxLayerNumOfFrame = 128 // MAX_LAYER_NUM_OF_FRAME, codec_app_def.h:48

// SEncParamBase, codec_app_def.h:525-535. Six 4-byte fields, no padding;
// size 24 on both 386 and amd64.
type encParamBase struct {
	iUsageType     int32   // off 0,  codec_app_def.h:526 (EUsageType)
	iPicWidth      int32   // off 4,  codec_app_def.h:529
	iPicHeight     int32   // off 8,  codec_app_def.h:530
	iTargetBitrate int32   // off 12, codec_app_def.h:531 (bps)
	iRCMode        int32   // off 16, codec_app_def.h:532 (RC_MODES)
	fMaxFrameRate  float32 // off 20, codec_app_def.h:533
}

// OpenH264Version, codec_app_def.h:67-72. Size 16, arch-independent.
type openh264Version struct {
	uMajor    uint32 // off 0
	uMinor    uint32 // off 4
	uRevision uint32 // off 8
	uReserved uint32 // off 12
}

// Options configures New. Width/Height must be positive and even.
type Options struct {
	Width      int
	Height     int
	Framerate  int // fps; <= 0 means 30
	BitrateBps int // target bitrate in bps
	GopFrames  int // keyframe interval in frames; <= 0 means 30
}

// Encoder wraps one ISVCEncoder instance. Not safe for concurrent use:
// one goroutine calls EncodeFrame sequentially.
type Encoder struct {
	self          unsafe.Pointer // ISVCEncoder*; word 0 is the vtable pointer
	vt            unsafe.Pointer // ISVCEncoderVtbl*
	width, height int
}

// New loads (once per process) the bundled, hash-verified DLL and creates
// an ISVCEncoder initialized with SEncParamBase — the documented
// basic-parameter path (codec_api.h:166-175); InitializeExt/SEncParamExt
// are not used. Usage is CAMERA_VIDEO_REAL_TIME with RC_BITRATE_MODE.
func New(opts Options) (*Encoder, error) {
	if opts.Width <= 0 || opts.Height <= 0 || opts.Width%2 != 0 || opts.Height%2 != 0 {
		return nil, errors.New("openh264: width/height must be positive and even")
	}
	if err := ensureLoaded(); err != nil {
		return nil, err
	}
	var self unsafe.Pointer
	r, _, _ := procCreateSVCEncoder.Call(uintptr(unsafe.Pointer(&self)))
	runtime.KeepAlive(&self)
	if r != cmResultSuccess || self == nil {
		return nil, fmt.Errorf("openh264: WelsCreateSVCEncoder ret=%d ptr=%v", r, self != nil)
	}
	e := &Encoder{self: self, width: opts.Width, height: opts.Height}
	e.vt = *(*unsafe.Pointer)(self) // vtable pointer = first word of the object

	fps := opts.Framerate
	if fps <= 0 {
		fps = 30
	}
	p := encParamBase{
		iUsageType:     usageCameraVideoRealTime,
		iPicWidth:      int32(opts.Width),
		iPicHeight:     int32(opts.Height),
		iTargetBitrate: int32(opts.BitrateBps),
		iRCMode:        rcBitrateMode,
		fMaxFrameRate:  float32(fps),
	}
	if r := e.vtcall(vtInitialize, uintptr(unsafe.Pointer(&p))); r != cmResultSuccess {
		e.close()
		return nil, fmt.Errorf("openh264: Initialize ret=%d", r)
	}
	runtime.KeepAlive(&p)

	// Declare the input color space per the header usage example
	// (codec_api.h:180-183). Frame input is converted to I420 first:
	// v2.4.0 rejects every other iColorFormat at EncodeFrame.
	if err := e.setOption(optDataFormat, videoFormatI420); err != nil {
		e.close()
		return nil, err
	}
	gop := opts.GopFrames
	if gop <= 0 {
		gop = 30
	}
	if err := e.setOption(optIDRInterval, int32(gop)); err != nil {
		e.close()
		return nil, err
	}
	return e, nil
}

// vtcall invokes a vtable slot. The member functions are EXTAPI = __cdecl
// (codec_api.h:49-53): a no-op under the win64 x64 ABI (SyscallN maps
// args to RCX,RDX,R8,R9 + stack, int return in RAX); on 386 __cdecl
// leaves stack cleanup to the caller and syscall.SyscallN restores SP
// after the call, so the Go side is safe either way.
func (e *Encoder) vtcall(slot int, args ...uintptr) uintptr {
	fn := *(*uintptr)(unsafe.Pointer(uintptr(e.vt) + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	all := append([]uintptr{uintptr(e.self)}, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	runtime.KeepAlive(e)
	return r
}

func (e *Encoder) setOption(option int32, value int32) error {
	r := e.vtcall(vtSetOption, uintptr(option), uintptr(unsafe.Pointer(&value)))
	runtime.KeepAlive(&value)
	if r != cmResultSuccess {
		return fmt.Errorf("openh264: SetOption(%d, %d) ret=%d", option, value, r)
	}
	return nil
}

// Picture is one I420 source picture: Y of W×H, U and V of (W/2)×(H/2),
// with row strides in bytes.
type Picture struct {
	Y, U, V  []byte
	StrideY  int
	StrideUV int
	PTSMS    int64 // timestamp in milliseconds
}

// EncodeFrame encodes pic, appends the frame's Annex-B bitstream to dst
// and reports whether the output is an IDR keyframe (EVideoFrameType,
// codec_def.h:70). The bitstream NALs reference encoder-internal buffers
// that stay valid until the next EncodeFrame call — copy out of dst
// before calling again.
func (e *Encoder) EncodeFrame(pic *Picture, dst []byte) ([]byte, bool, error) {
	sp := newSourcePicture(pic, e.width, e.height)
	var info frameBSInfo // the DLL expects a zeroed SFrameBSInfo
	r := e.vtcall(vtEncodeFrame, uintptr(unsafe.Pointer(&sp)), uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(&sp)
	runtime.KeepAlive(&info)
	runtime.KeepAlive(pic)
	if r != cmResultSuccess {
		return dst, false, fmt.Errorf("openh264: EncodeFrame ret=%d", r)
	}
	return assemble(&info, dst), info.eFrameType == frameTypeIDR, nil
}

// newSourcePicture fills an SSourcePicture for one I420 picture: strides
// w / w/2 / w/2 and plane pointers in Y, Cb, Cr order, mirroring the
// header usage example (codec_api.h:192-202). On 386 uiTimeStamp stays 0:
// Go places int64 fields 4-byte aligned while the MSVC x86 ABI aligns
// long long to 8, so the field may sit one dword off the DLL's view —
// zeroing every byte makes that drift harmless (structs_windows_386.go).
func newSourcePicture(pic *Picture, w, h int) sourcePicture {
	var sp sourcePicture
	sp.iColorFormat = videoFormatI420
	sp.iStride[0] = int32(pic.StrideY)
	sp.iStride[1] = int32(pic.StrideUV)
	sp.iStride[2] = int32(pic.StrideUV)
	sp.pData[0] = unsafe.Pointer(&pic.Y[0])
	sp.pData[1] = unsafe.Pointer(&pic.U[0])
	sp.pData[2] = unsafe.Pointer(&pic.V[0])
	sp.iPicWidth = int32(w)
	sp.iPicHeight = int32(h)
	if runtime.GOARCH != "386" {
		sp.uiTimeStamp = pic.PTSMS
	}
	return sp
}

// assemble concatenates the frame's layer buffers into dst and returns the
// extended slice. SFrameBSInfo has no per-layer length field: a layer's
// size is the sum of pNalLengthInByte[0..iNalCount-1]
// (codec_app_def.h:635-637). openh264 emits 4-byte start codes inside the
// NAL buffers — no start-code post-processing needed.
func assemble(info *frameBSInfo, dst []byte) []byte {
	layers := int(info.iLayerNum)
	if layers < 0 || layers > maxLayerNumOfFrame {
		layers = maxLayerNumOfFrame
	}
	for li := 0; li < layers; li++ {
		l := &info.sLayerInfo[li]
		n := int(l.iNalCount)
		if n <= 0 || l.pNalLengthInByte == nil || l.pBsBuf == nil {
			continue
		}
		lens := unsafe.Slice((*int32)(unsafe.Pointer(l.pNalLengthInByte)), n)
		// TODO(v0.2.1): cap per-layer byte totals against a corrupt
		// iNalCount/length combination from the DLL.
		total := 0
		for _, x := range lens {
			if x > 0 {
				total += int(x)
			}
		}
		bs := unsafe.Slice((*byte)(unsafe.Pointer(l.pBsBuf)), total)
		dst = append(dst, bs...)
	}
	return dst
}

// Close releases the encoder via the WelsDestroySVCEncoder export
// (codec_api.h:552); the virtual destructor vtable slot is never called.
func (e *Encoder) Close() error {
	e.close()
	return nil
}

func (e *Encoder) close() {
	if e == nil || e.self == nil {
		return
	}
	procDestroySVCEncoder.Call(uintptr(e.self))
	e.self = nil
}
