//go:build windows && amd64

// Video layer of the D3D11 syscall surface: the BGRA->NV12 VideoProcessor
// stage and the device->adapter identification route. Everything here is a
// port of the proven hw-mft-lab discipline
// (bench/hw-mft-lab/d3d.go: newVPSession/bltTo/newOutputSlot/readbackTexture
// plus the SDK 10.0.22621.0 vtable tables). No cgo.
package d3d

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IIDs (dxgi.h / d3d11.h, SDK 10.0.22621.0).
var (
	// IIDID3D11Texture2D — the surface IID MFCreateDXGISurfaceBuffer wraps
	// (d3d11.h:15139; lab-proven).
	IIDID3D11Texture2D = guid(0x6F15AAF2, 0xD208, 0x4E89, [8]byte{0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C})
	// IID_IDXGIDevice (dxgi.h:3118) — the device->adapter route.
	// TRANSCRIPTION WARNING: the hw-mft-lab notes carry a constant NAMED
	// iidIDXGIDevice1 whose VALUE {54ec77fa-1377-4426-8d32-0a2c0e5d3c8e}
	// matches NEITHER IID_IDXGIDevice (the SDK-true value below) NOR
	// IID_IDXGIDevice1 ({77db970f-6276-48ba-ba28-070143b4392c}) — QI with
	// it fails E_NOINTERFACE (0x80004002) everywhere, which fully explains
	// the lab's recorded "broken interface resolution" quirk. The value
	// below is verified in the SDK header AND live on the i7 bench
	// (2026-12-18, both adapters return their exact vendor/LUID via
	// GetAdapter).
	IIDXGIDevice = guid(0x54EC77FA, 0x1377, 0x44E6, [8]byte{0x8C, 0x32, 0x88, 0xFD, 0x5F, 0x44, 0xC8, 0x4C})
	// IID_ID3D11VideoDevice / IID_ID3D11VideoContext — the VideoProcessor
	// views (d3d11.h:15171/15170; lab-proven on the i7 bench).
	IIDID3D11VideoDevice  = guid(0x10EC4D5B, 0x975A, 0x4689, [8]byte{0xB9, 0xE4, 0xD0, 0xAA, 0xC3, 0x0F, 0xE3, 0x33})
	IIDID3D11VideoContext = guid(0x61F21C45, 0x3C0E, 0x4A74, [8]byte{0x9C, 0xEA, 0x67, 0x10, 0x0D, 0x9A, 0xD5, 0xE4})
)

// DXGI formats, D3D11 usage/bind/access flags (dxgiformat.h / d3d11.h).
const (
	FormatB8G8R8A8UNORM = 87      // DXGI_FORMAT_B8G8R8A8_UNORM
	FormatNV12          = 103     // DXGI_FORMAT_NV12
	UsageDefault        = 0       // D3D11_USAGE_DEFAULT
	UsageStaging        = 3       // D3D11_USAGE_STAGING
	BindShaderResource  = 0x8     // D3D11_BIND_SHADER_RESOURCE
	BindRenderTarget    = 0x20    // D3D11_BIND_RENDER_TARGET
	CPUAccessRead       = 0x20000 // D3D11_CPU_ACCESS_READ
	MapRead             = 1       // D3D11_MAP_READ

	// VPColorSpace601Studio is the proven BT.601 studio-range value of
	// D3D11_VIDEO_PROCESSOR_COLOR_SPACE (d3d11.h:10778): Usage=0,
	// RGB_Range=0 (full RGB in), YCbCr_Matrix=0 (BT.601), YCbCr_xvYCC=0,
	// Nominal_Range=1 (16..235 studio range out). goencode's public
	// ColorSpaceBT601Studio maps to exactly this; pinned by tests on both
	// sides.
	VPColorSpace601Studio = 1 << 4
)

// D3D11/DXGI vtable slots (SDK 10.0.22621.0 headers; hw-mft-lab pinned and
// live-proven).
const (
	SlotCreateTexture2D      = 5   // ID3D11Device::CreateTexture2D
	SlotGetImmediateContext  = 40  // ID3D11Device::GetImmediateContext (void)
	SlotTextureGetDesc       = 10  // ID3D11Texture2D::GetDesc
	SlotCtxMap               = 14  // ID3D11DeviceContext::Map
	SlotCtxUnmap             = 15  // ID3D11DeviceContext::Unmap
	SlotCtxCopyResource      = 47  // ID3D11DeviceContext::CopyResource
	SlotCtxUpdateSubresource = 48  // ID3D11DeviceContext::UpdateSubresource
	SlotCtxFlush             = 111 // ID3D11DeviceContext::Flush

	SlotCreateVideoProcessor = 4  // ID3D11VideoDevice (extends IUnknown)
	SlotCreateVPInputView    = 8  // ID3D11VideoDevice::CreateVideoProcessorInputView
	SlotCreateVPOutputView   = 9  // ID3D11VideoDevice::CreateVideoProcessorOutputView
	SlotCreateVPEnumerator   = 10 // ID3D11VideoDevice::CreateVideoProcessorEnumerator

	SlotSetOutputColorSpace = 15 // ID3D11VideoContext (extends ID3D11DeviceChild)
	SlotSetStreamColorSpace = 28
	SlotSetStreamSourceRect = 30
	SlotSetStreamDestRect   = 31
	SlotVideoProcessorBlt   = 53

	// SlotDXGIDeviceGetAdapter: IDXGIDevice::GetAdapter — IUnknown 0-2,
	// IDXGIObject 3-6 (SetPrivateData=3, SetPrivateDataInterface=4,
	// GetPrivateData=5, GetParent=6), GetAdapter=7 (dxgi.h declaration
	// order; live-proven on the i7 bench).
	SlotDXGIDeviceGetAdapter = 7
)

// texture2DDesc is D3D11_TEXTURE2D_DESC (d3d11.h:2811).
type texture2DDesc struct {
	width          uint32
	height         uint32
	mipLevels      uint32
	arraySize      uint32
	format         uint32
	sampleDesc     [2]uint32 // count, quality
	usage          uint32
	bindFlags      uint32
	cpuAccessFlags uint32
	miscFlags      uint32
}

// mappedSubresource is D3D11_MAPPED_SUBRESOURCE (16 bytes on x64).
type mappedSubresource struct {
	data       unsafe.Pointer
	rowPitch   uint32
	depthPitch uint32
}

// rect is RECT for the VP stream source/dest rects.
type rect struct{ left, top, right, bottom int32 }

// queryInterface calls IUnknown::QueryInterface (slot 0) and returns the
// requested interface pointer (nil on failure) plus the HRESULT.
func queryInterface(p unsafe.Pointer, iid *windows.GUID) (unsafe.Pointer, uintptr) {
	var out unsafe.Pointer
	r := call(p, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if r != 0 {
		return nil, r
	}
	return out, 0
}

// AdapterOfDevice identifies the DXGI adapter a D3D11 device lives on
// (IDXGIDevice::GetAdapter -> IDXGIAdapter1::GetDesc1). This is the GPU
// encoder's adapter probe: the adapter is FIXED by the caller's device, so
// this is a lookup, not a search — no LUID shopping. Primary is not
// determined here (irrelevant for a fixed adapter; see Adapters for the
// inventory with Primary).
func AdapterOfDevice(dev unsafe.Pointer) (Adapter, error) {
	if dev == nil {
		return Adapter{}, errors.New("d3d: nil device")
	}
	gd, hr := queryInterface(dev, &IIDXGIDevice)
	if hr != 0 || gd == nil {
		return Adapter{}, fmt.Errorf("QueryInterface(IDXGIDevice): hr=0x%08x", hr)
	}
	defer release(gd)
	var ad unsafe.Pointer
	if hr := call(gd, SlotDXGIDeviceGetAdapter, uintptr(unsafe.Pointer(&ad))); hr != 0 || ad == nil {
		return Adapter{}, fmt.Errorf("GetAdapter: hr=0x%08x", hr)
	}
	defer release(ad)
	var desc dxgiAdapterDesc1
	if hr := call(ad, adapterSlotGetDesc1, uintptr(unsafe.Pointer(&desc))); hr != 0 {
		return Adapter{}, fmt.Errorf("GetDesc1: hr=0x%08x", hr)
	}
	return Adapter{
		Description: windows.UTF16ToString(desc.description[:]),
		VendorID:    desc.vendorID,
		DeviceID:    desc.deviceID,
		LUID:        desc.adapterLUID,
		IsSoftware:  desc.flags&adapterFlagSoftware != 0,
	}, nil
}

// VPStage is the BGRA->NV12 VideoProcessor conversion stage bound to one
// D3D11 device (the caller's capture device in the GPU zero-copy path).
//
// Color spaces (the parameterization seam): the D3D11 VP stream and output
// color-space bits are set once at construction from the caller's value
// (goencode maps its public ColorSpace knob to these bits; BT.601 studio
// range is the proven byte-parity default).
//
// Ownership: every Convert call produces a FRESH NV12 texture — nothing an
// encoder MFT has seen is ever rewritten (hw-mft-lab discipline). The
// source texture is read-only: one VP input view is created and released
// around the synchronous Blt. The stage holds no per-frame state.
//
// The bound device is NOT owned: Release frees the stage's own references
// only (immediate context, video device/context views, processor,
// enumerator).
type VPStage struct {
	dev            unsafe.Pointer // bound device — never released here
	ctx            unsafe.Pointer // immediate context (our reference)
	videoDev       unsafe.Pointer // ID3D11VideoDevice view
	videoCtx       unsafe.Pointer // ID3D11VideoContext view
	enum           unsafe.Pointer // ID3D11VideoProcessorEnumerator
	vp             unsafe.Pointer // ID3D11VideoProcessor
	w, h           int            // NV12 output size
	colorSpaceBits uint32
}

// vpContentDesc is D3D11_VIDEO_PROCESSOR_CONTENT_DESC (d3d11.h:10507).
type vpContentDesc struct {
	inputFrameFormat uint32
	inputFrameRate   [2]uint32 // numerator, denominator
	inputWidth       uint32
	inputHeight      uint32
	outputFrameRate  [2]uint32
	outputWidth      uint32
	outputHeight     uint32
	usage            uint32
}

// vpInputStreamViewDesc is D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC; the
// Texture2D union member is D3D11_TEX2D_VPIV {MipSlice, ArraySlice}
// (d3d11.h:11814).
type vpInputStreamViewDesc struct {
	fourCC        uint32
	viewDimension uint32
	mipSlice      uint32
	arraySlice    uint32
}

// vpOutputStreamViewDesc is D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC.
type vpOutputStreamViewDesc struct {
	viewDimension uint32
	mipSlice      uint32
}

// vpStream is D3D11_VIDEO_PROCESSOR_STREAM (d3d11.h:10835; includes the
// stereo-right pointer fields — 72 bytes on x64).
type vpStream struct {
	enable                int32
	outputIndex           uint32
	inputFrameOrField     uint32
	pastFrames            uint32
	futureFrames          uint32
	ppPastSurfaces        unsafe.Pointer
	inputSurface          unsafe.Pointer
	ppFutureSurfaces      unsafe.Pointer
	ppPastSurfacesRight   unsafe.Pointer
	inputSurfaceRight     unsafe.Pointer
	ppFutureSurfacesRight unsafe.Pointer
}

// NewVPStage creates the VideoProcessor chain on dev with the given NV12
// output size and color-space bits (goencode passes its ColorSpace knob
// mapping; VPColorSpace601Studio is the proven value). The stage holds its
// own references; dev is borrowed.
func NewVPStage(dev unsafe.Pointer, w, h int, colorSpaceBits uint32) (*VPStage, error) {
	if dev == nil {
		return nil, errors.New("d3d: nil device")
	}
	if w <= 0 || h <= 0 || w%2 != 0 || h%2 != 0 {
		return nil, fmt.Errorf("d3d: VP output size %dx%d must be positive and even", w, h)
	}
	videoDev, hr := queryInterface(dev, &IIDID3D11VideoDevice)
	if hr != 0 || videoDev == nil {
		return nil, fmt.Errorf("QueryInterface(ID3D11VideoDevice): hr=0x%08x", hr)
	}
	var ctx unsafe.Pointer
	call(dev, SlotGetImmediateContext, uintptr(unsafe.Pointer(&ctx))) // void getter
	if ctx == nil {
		release(videoDev)
		return nil, errors.New("GetImmediateContext returned nil")
	}
	videoCtx, hr := queryInterface(ctx, &IIDID3D11VideoContext)
	if hr != 0 || videoCtx == nil {
		release(ctx)
		release(videoDev)
		return nil, fmt.Errorf("QueryInterface(ID3D11VideoContext): hr=0x%08x", hr)
	}
	s := &VPStage{dev: dev, ctx: ctx, videoDev: videoDev, videoCtx: videoCtx, w: w, h: h, colorSpaceBits: colorSpaceBits}

	// Frame rates are PINNED to 30/1 (the lab's proven pass-through shape),
	// NOT derived from Options.Framerate — deliberately inert: the
	// enumerator content-desc rates only steer rate-conversion/deinterlace
	// hints, the MFT media types DO carry the configured fps, and
	// frame-at-a-time progressive Blt has no rate semantics. PTS/duration
	// flow from the frame itself.
	desc := vpContentDesc{
		inputFrameFormat: 0, // D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE
		inputFrameRate:   [2]uint32{30, 1},
		inputWidth:       uint32(w), inputHeight: uint32(h),
		outputFrameRate: [2]uint32{30, 1},
		outputWidth:     uint32(w), outputHeight: uint32(h),
	}
	r := call(videoDev, SlotCreateVPEnumerator,
		uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&s.enum)))
	if r != 0 || s.enum == nil {
		s.Release()
		return nil, fmt.Errorf("CreateVideoProcessorEnumerator: hr=0x%08x", r)
	}
	r = call(videoDev, SlotCreateVideoProcessor,
		uintptr(s.enum), 0, uintptr(unsafe.Pointer(&s.vp)))
	if r != 0 || s.vp == nil {
		s.Release()
		return nil, fmt.Errorf("CreateVideoProcessor: hr=0x%08x", r)
	}
	// Color spaces: stream and output carry the SAME proven bits
	// (hw-mft-lab newVPSession discipline; the value comes from the caller's
	// ColorSpace knob mapping).
	cs := colorSpaceBits
	call(videoCtx, SlotSetStreamColorSpace, uintptr(s.vp), 0, uintptr(unsafe.Pointer(&cs)))
	call(videoCtx, SlotSetOutputColorSpace, uintptr(s.vp), uintptr(unsafe.Pointer(&cs)))
	return s, nil
}

// createNV12 allocates one FRESH NV12 texture (default usage, VP output
// binds — the lab newOutputSlot shape).
func (s *VPStage) createNV12() unsafe.Pointer {
	var tex unsafe.Pointer
	desc := texture2DDesc{
		width: uint32(s.w), height: uint32(s.h), mipLevels: 1, arraySize: 1,
		format: FormatNV12, sampleDesc: [2]uint32{1, 0},
		usage: UsageDefault, bindFlags: BindRenderTarget | BindShaderResource,
	}
	if r := call(s.dev, SlotCreateTexture2D,
		uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&tex))); r != 0 {
		return nil
	}
	return tex
}

// CreateBGRA allocates a default-usage BGRA texture with the
// SRV|RENDER_TARGET binds — the only bind set this driver family accepts
// for VP input views (hw-mft-lab note). The caller owns the reference.
// Content-prep surface: production sources come from the capture layer.
func (s *VPStage) CreateBGRA(w, h int) unsafe.Pointer {
	var tex unsafe.Pointer
	desc := texture2DDesc{
		width: uint32(w), height: uint32(h), mipLevels: 1, arraySize: 1,
		format: FormatB8G8R8A8UNORM, sampleDesc: [2]uint32{1, 0},
		usage: UsageDefault, bindFlags: BindShaderResource | BindRenderTarget,
	}
	if r := call(s.dev, SlotCreateTexture2D,
		uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&tex))); r != 0 {
		return nil
	}
	return tex
}

// UpdateTexture uploads BGRA bytes into a default texture
// (UpdateSubresource) — content preparation for synthetic sources.
func (s *VPStage) UpdateTexture(tex unsafe.Pointer, data []byte, w, h int) {
	call(s.ctx, SlotCtxUpdateSubresource, uintptr(tex), 0, 0,
		uintptr(unsafe.Pointer(&data[0])), uintptr(w*4), 0)
}

// Flush submits queued GPU work (ID3D11DeviceContext::Flush) — the lab
// order is Blt -> release views -> Flush -> MF surface-buffer wrap.
func (s *VPStage) Flush() {
	call(s.ctx, SlotCtxFlush, 0, 0)
}

// Convert converts one BGRA source frame into a FRESH NV12 texture (the
// per-frame unique-texture ownership discipline). srcW/srcH are the source
// pixel size (any even positive size; the VideoProcessor scales to the
// stage's configured output). The source is read-only: the VP input view
// lives only inside this call. Returns the texture; the caller owns one
// reference and drops it right after its consumer's submit
// (release-after-submit). On error everything this call created is
// released.
func (s *VPStage) Convert(src unsafe.Pointer, srcW, srcH int) (unsafe.Pointer, error) {
	if s.vp == nil {
		return nil, errors.New("d3d: VP stage closed")
	}
	if src == nil {
		return nil, errors.New("d3d: nil source texture")
	}
	tex := s.createNV12()
	if tex == nil {
		return nil, errors.New("d3d: NV12 texture creation failed")
	}
	keep := false
	defer func() {
		if !keep {
			release(tex)
		}
	}()

	ovd := vpOutputStreamViewDesc{viewDimension: 1, mipSlice: 0}
	var outView unsafe.Pointer
	if r := call(s.videoDev, SlotCreateVPOutputView,
		uintptr(tex), uintptr(s.enum), uintptr(unsafe.Pointer(&ovd)), uintptr(unsafe.Pointer(&outView))); r != 0 || outView == nil {
		return nil, fmt.Errorf("CreateVideoProcessorOutputView: hr=0x%08x", r)
	}
	ivd := vpInputStreamViewDesc{viewDimension: 1, mipSlice: 0, arraySlice: 0}
	var inView unsafe.Pointer
	if r := call(s.videoDev, SlotCreateVPInputView,
		uintptr(src), uintptr(s.enum), uintptr(unsafe.Pointer(&ivd)), uintptr(unsafe.Pointer(&inView))); r != 0 || inView == nil {
		release(outView)
		return nil, fmt.Errorf("CreateVideoProcessorInputView: hr=0x%08x (the source texture may lack the D3D11_BIND_RENDER_TARGET bind — this driver rejects VP input views without it)", r)
	}

	sr := rect{left: 0, top: 0, right: int32(srcW), bottom: int32(srcH)}
	dr := rect{left: 0, top: 0, right: int32(s.w), bottom: int32(s.h)}
	call(s.videoCtx, SlotSetStreamSourceRect, uintptr(s.vp), 0, 1, uintptr(unsafe.Pointer(&sr)))
	call(s.videoCtx, SlotSetStreamDestRect, uintptr(s.vp), 0, 1, uintptr(unsafe.Pointer(&dr)))
	stream := vpStream{
		enable:       1,
		inputSurface: inView,
	}
	hr := call(s.videoCtx, SlotVideoProcessorBlt,
		uintptr(s.vp), uintptr(outView), 0, 1, uintptr(unsafe.Pointer(&stream)))
	// Views live only inside the call (the lab releases the input view right
	// after the synchronous Blt and the output view right after it).
	release(inView)
	release(outView)
	if hr != 0 {
		return nil, fmt.Errorf("VideoProcessorBlt: hr=0x%08x", hr)
	}
	s.Flush()
	keep = true
	return tex, nil
}

// Readback copies a texture to a staging texture and copies the mapped rows
// into a fresh slice — the lab readbackTexture port (rows = h for BGRA,
// h+h/2 for NV12; bytesPerRow = w*4 for BGRA, w for NV12). Returns the
// bytes and the mapped row pitch. The PSNR gate reads through this.
func (s *VPStage) Readback(tex unsafe.Pointer, w, h, format uint32, rows, bytesPerRow int) ([]byte, int, error) {
	if s.vp == nil {
		return nil, 0, errors.New("d3d: VP stage closed")
	}
	var staging unsafe.Pointer
	desc := texture2DDesc{
		width: w, height: h, mipLevels: 1, arraySize: 1,
		format: format, sampleDesc: [2]uint32{1, 0},
		usage: UsageStaging, cpuAccessFlags: CPUAccessRead,
	}
	if r := call(s.dev, SlotCreateTexture2D,
		uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&staging))); r != 0 || staging == nil {
		return nil, 0, fmt.Errorf("staging texture creation: hr=0x%08x", r)
	}
	defer release(staging)
	call(s.ctx, SlotCtxCopyResource, uintptr(staging), uintptr(tex))
	var mapped mappedSubresource
	if r := call(s.ctx, SlotCtxMap, uintptr(staging), 0, uintptr(MapRead), 0, uintptr(unsafe.Pointer(&mapped))); r != 0 {
		return nil, 0, fmt.Errorf("Map: hr=0x%08x", r)
	}
	defer call(s.ctx, SlotCtxUnmap, uintptr(staging), 0)
	if mapped.data == nil || mapped.rowPitch == 0 {
		return nil, 0, errors.New("Map returned null data")
	}
	out := make([]byte, rows*bytesPerRow)
	src := unsafe.Slice((*byte)(mapped.data), uintptr(mapped.rowPitch)*uintptr(rows))
	for y := 0; y < rows; y++ {
		off := uintptr(y) * uintptr(mapped.rowPitch)
		copy(out[y*bytesPerRow:(y+1)*bytesPerRow], src[off:off+uintptr(bytesPerRow)])
	}
	return out, int(mapped.rowPitch), nil
}

// Release frees the stage's own COM references (video context, video
// device, processor, enumerator, immediate context). The bound device is
// NOT released — the caller owns it. Safe to call twice.
func (s *VPStage) Release() {
	for _, p := range []unsafe.Pointer{s.videoCtx, s.videoDev, s.vp, s.enum, s.ctx} {
		if p != nil {
			release(p)
		}
	}
	s.videoCtx, s.videoDev, s.vp, s.enum, s.ctx = nil, nil, nil, nil, nil
}
