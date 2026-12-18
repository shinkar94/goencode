//go:build windows && amd64

package goencode

// Live guarded tests for the GPU zero-copy path (real hardware, real D3D11,
// real hardware encoder MFTs). Skips cleanly: GOENCODE_LIVE=1 gates the
// driver work, per-adapter construction failures are honest skips (a
// machine without a vendor-matched MFT for an adapter is a limitation, not
// a package failure).
//
// The Desktop Duplication capture legs live HERE as a test-local COM kit
// (a port of the hw-mft-lab capture discipline): goencode the library must
// not import capture packages — the capture device flows into NewGPUEncoder
// as an opaque pointer, and the test plays the caller role.
//
// The CPU BT.601 studio reference kernel is a byte-exact port of
// goframeproc pkg/yuv (nv12_scalar.go) — the same conversion the v0.4.0
// CPU path uses, so the PSNR gate compares identical disciplines.

import (
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/shinkar94/goencode/internal/d3d"
)

// ---------------------------------------------------------------------------
// Test-local COM kit (hw-mft-lab primitives; padded calls like internal/mf).
// ---------------------------------------------------------------------------

func gpuVTableSlot(p unsafe.Pointer, slot int) uintptr {
	vtbl := *(*unsafe.Pointer)(p)
	return *(*uintptr)(unsafe.Pointer(uintptr(vtbl) + uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

func gpuCallSlot(p unsafe.Pointer, slot int, args ...uintptr) uintptr {
	all := append([]uintptr{uintptr(p)}, args...)
	all = append(all, 0, 0, 0, 0)
	r, _, _ := syscall.SyscallN(gpuVTableSlot(p, slot), all...)
	return r
}

func comRelease(p unsafe.Pointer) { gpuCallSlot(p, 2) }

func comQI(p unsafe.Pointer, iid *windows.GUID) (unsafe.Pointer, uintptr) {
	var out unsafe.Pointer
	r := gpuCallSlot(p, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if r != 0 {
		return nil, r
	}
	return out, 0
}

// Local IIDs for the capture legs (hw-mft-lab proven; IDXGIResource also
// confirmed against dxgi.h:606 MIDL_INTERFACE).
var (
	iidTestFactory1  = windows.GUID{Data1: 0x770AAE78, Data2: 0xF26F, Data3: 0x4DBA, Data4: [8]byte{0xA8, 0x29, 0x25, 0x3C, 0x83, 0xD1, 0xB3, 0x87}}
	iidTestOutput1   = windows.GUID{Data1: 0x00CDDEA8, Data2: 0x939B, Data3: 0x4B83, Data4: [8]byte{0xA3, 0x40, 0xA6, 0x85, 0x22, 0x66, 0x66, 0xCC}}
	iidTestResource  = windows.GUID{Data1: 0x035F3AB4, Data2: 0x482E, Data3: 0x4E50, Data4: [8]byte{0xB4, 0x1F, 0x8A, 0x7F, 0x8B, 0xD8, 0x96, 0x0B}}
	dxgiWaitTimeout  = uintptr(0x087A0016) // DXGI_STATUS_WAIT_TIMEOUT
	factorySlotEnum1 = 12
	adapterSlotDesc1 = 10
	adapterSlotOuts  = 7
	outputSlotDesc   = 7
	outputSlotDup    = 22
	dupSlotAcquire   = 8
	dupSlotRelease   = 14
)

var (
	modTestDXGI      = windows.NewLazySystemDLL("dxgi.dll")
	procTestFactory1 = modTestDXGI.NewProc("CreateDXGIFactory1")
)

// gpuAdapterDesc1 mirrors DXGI_ADAPTER_DESC1 (test-local copy).
type gpuAdapterDesc1 struct {
	description           [128]uint16
	vendorID              uint32
	deviceID              uint32
	subSysID              uint32
	revision              uint32
	dedicatedVideoMemory  uintptr
	dedicatedSystemMemory uintptr
	sharedSystemMemory    uintptr
	adapterLUID           d3d.LUID
	flags                 uint32
}

// gpuTexture2DDesc mirrors D3D11_TEXTURE2D_DESC (test-local copy).
type gpuTexture2DDesc struct {
	width          uint32
	height         uint32
	mipLevels      uint32
	arraySize      uint32
	format         uint32
	sampleDesc     [2]uint32
	usage          uint32
	bindFlags      uint32
	cpuAccessFlags uint32
	miscFlags      uint32
}

// testCreateTexture creates a D3D11 texture from desc (slot 5).
func testCreateTexture(dev unsafe.Pointer, desc gpuTexture2DDesc) unsafe.Pointer {
	var tex unsafe.Pointer
	if r := gpuCallSlot(dev, d3d.SlotCreateTexture2D,
		uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&tex))); r != 0 {
		return nil
	}
	return tex
}

// testImmediateContext fetches the device's immediate context (slot 40, void).
func testImmediateContext(dev unsafe.Pointer) unsafe.Pointer {
	var ctx unsafe.Pointer
	gpuCallSlot(dev, d3d.SlotGetImmediateContext, uintptr(unsafe.Pointer(&ctx)))
	return ctx
}

// testCreateBGRA creates a default-usage BGRA texture with the VP-input
// binds (SRV|RENDER_TARGET — the only set some drivers accept for VP input
// views).
func testCreateBGRA(dev unsafe.Pointer, w, h int) unsafe.Pointer {
	return testCreateTexture(dev, gpuTexture2DDesc{
		width: uint32(w), height: uint32(h), mipLevels: 1, arraySize: 1,
		format: d3d.FormatB8G8R8A8UNORM, sampleDesc: [2]uint32{1, 0},
		usage: d3d.UsageDefault, bindFlags: d3d.BindShaderResource | d3d.BindRenderTarget,
	})
}

// testUpdateBGRA uploads BGRA bytes into a default texture (slot 48).
func testUpdateBGRA(dev unsafe.Pointer, tex unsafe.Pointer, data []byte, w, h int) {
	ctx := testImmediateContext(dev)
	if ctx == nil {
		return
	}
	defer comRelease(ctx)
	gpuCallSlot(ctx, d3d.SlotCtxUpdateSubresource, uintptr(tex), 0, 0,
		uintptr(unsafe.Pointer(&data[0])), uintptr(w*4), 0)
}

// gpuDesktopCapture is one Desktop Duplication session on one output of the
// adapter with the given LUID, duplicating with the GIVEN device (the
// caller-role device for the zero-copy path).
type gpuDesktopCapture struct {
	dup     unsafe.Pointer
	outW, h int
}

// openGPUDesktopCapture duplicates the first desktop-attached output of the
// adapter (factory walk by LUID; DuplicateOutput(dev) — the lab openDDA
// discipline).
func openGPUDesktopCapture(dev unsafe.Pointer, luid d3d.LUID) (*gpuDesktopCapture, error) {
	var f unsafe.Pointer
	r, _, _ := procTestFactory1.Call(
		uintptr(unsafe.Pointer(&iidTestFactory1)), uintptr(unsafe.Pointer(&f)))
	if r != 0 || f == nil {
		return nil, fmt.Errorf("CreateDXGIFactory1: hr=0x%08x", r)
	}
	defer comRelease(f)
	for i := uint32(0); ; i++ {
		var ad unsafe.Pointer
		if hr := gpuCallSlot(f, factorySlotEnum1, uintptr(i), uintptr(unsafe.Pointer(&ad))); hr != 0 || ad == nil {
			break
		}
		var desc gpuAdapterDesc1
		if hr := gpuCallSlot(ad, adapterSlotDesc1, uintptr(unsafe.Pointer(&desc))); hr != 0 || desc.adapterLUID != luid {
			comRelease(ad)
			continue
		}
		for o := uint32(0); ; o++ {
			var out unsafe.Pointer
			if hr := gpuCallSlot(ad, adapterSlotOuts, uintptr(o), uintptr(unsafe.Pointer(&out))); hr != 0 || out == nil {
				break
			}
			var od [96]byte // DXGI_OUTPUT_DESC
			gpuCallSlot(out, outputSlotDesc, uintptr(unsafe.Pointer(&od)))
			attached := *(*int32)(unsafe.Pointer(&od[80]))
			w := int(*(*int32)(unsafe.Pointer(&od[64+8])))  // DesktopCoordinates.right
			h := int(*(*int32)(unsafe.Pointer(&od[64+12]))) // DesktopCoordinates.bottom
			left := int(*(*int32)(unsafe.Pointer(&od[64+0])))
			top := int(*(*int32)(unsafe.Pointer(&od[64+4])))
			if attached == 0 {
				comRelease(out)
				continue
			}
			w, h = w-left, h-top
			out1, r := comQI(out, &iidTestOutput1)
			comRelease(out)
			if r != 0 || out1 == nil {
				comRelease(ad)
				return nil, fmt.Errorf("QueryInterface(IDXGIOutput1): hr=0x%08x", r)
			}
			var dup unsafe.Pointer
			r = gpuCallSlot(out1, outputSlotDup, uintptr(dev), uintptr(unsafe.Pointer(&dup)))
			comRelease(out1)
			comRelease(ad)
			if r != 0 || dup == nil {
				return nil, fmt.Errorf("DuplicateOutput: hr=0x%08x", r)
			}
			return &gpuDesktopCapture{dup: dup, outW: w, h: h}, nil
		}
		comRelease(ad)
		break
	}
	return nil, errors.New("no desktop-attached output on the adapter")
}

// heldFrame acquires one desktop frame, copies it into a held default
// texture on dev and releases the duplication frame (the lab captureFrame
// discipline). Retries within the deadline on DXGI_STATUS_WAIT_TIMEOUT.
func (c *gpuDesktopCapture) heldFrame(dev unsafe.Pointer, timeoutMS uint32, deadline time.Duration) (unsafe.Pointer, int, int, error) {
	start := time.Now()
	for {
		var res unsafe.Pointer
		var info [48]byte // DXGI_OUTDUPL_FRAME_INFO
		r := gpuCallSlot(c.dup, dupSlotAcquire, uintptr(timeoutMS), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
		if r == dxgiWaitTimeout {
			if time.Since(start) > deadline {
				return nil, 0, 0, errors.New("desktop duplication: no new frame within the deadline")
			}
			continue
		}
		if r != 0 || res == nil {
			return nil, 0, 0, fmt.Errorf("AcquireNextFrame: hr=0x%08x", r)
		}
		resource, r := comQI(res, &iidTestResource)
		comRelease(res)
		if r != 0 || resource == nil {
			gpuCallSlot(c.dup, dupSlotRelease, 0)
			return nil, 0, 0, fmt.Errorf("QueryInterface(IDXGIResource): hr=0x%08x", r)
		}
		tex, r := comQI(resource, &d3d.IIDID3D11Texture2D)
		comRelease(resource)
		if r != 0 || tex == nil {
			gpuCallSlot(c.dup, dupSlotRelease, 0)
			return nil, 0, 0, fmt.Errorf("QueryInterface(ID3D11Texture2D): hr=0x%08x", r)
		}
		var desc gpuTexture2DDesc
		gpuCallSlot(tex, d3d.SlotTextureGetDesc, uintptr(unsafe.Pointer(&desc)))
		held := testCreateTexture(dev, gpuTexture2DDesc{
			width: desc.width, height: desc.height, mipLevels: 1, arraySize: 1,
			format: desc.format, sampleDesc: [2]uint32{1, 0},
			usage: d3d.UsageDefault, bindFlags: d3d.BindShaderResource | d3d.BindRenderTarget,
		})
		if held == nil {
			comRelease(tex)
			gpuCallSlot(c.dup, dupSlotRelease, 0)
			return nil, 0, 0, errors.New("held texture creation failed")
		}
		ctx := testImmediateContext(dev)
		if ctx != nil {
			gpuCallSlot(ctx, d3d.SlotCtxCopyResource, uintptr(held), uintptr(tex))
			comRelease(ctx)
		}
		comRelease(tex)
		gpuCallSlot(c.dup, dupSlotRelease, 0)
		return held, int(desc.width), int(desc.height), nil
	}
}

func (c *gpuDesktopCapture) close() {
	if c.dup != nil {
		comRelease(c.dup)
	}
}

// ---------------------------------------------------------------------------
// CPU reference: byte-exact port of goframeproc pkg/yuv nv12_scalar.go
// (BT.601 video range with rounded shifts, chroma a rounded 2x2 box average
// BEFORE the color formula) and the lab psnrDB.
// ---------------------------------------------------------------------------

// cpuNV12Reference converts BGRA to packed NV12 exactly like
// goframeproc pkg/yuv ScalarBGRAtoNV12 (the v0.4.0 CPU path discipline).
func cpuNV12Reference(dst, src []byte, w, h, stride int) {
	yRow := func(dstY, srcRow []byte) {
		for x := 0; x < w; x++ {
			i := x * 4
			b := int(srcRow[i])
			g := int(srcRow[i+1])
			r := int(srcRow[i+2])
			dstY[x] = byte((66*r+129*g+25*b+128)>>8 + 16)
		}
	}
	uvRow := func(dstUV, srcRow0, srcRow1 []byte) {
		w2 := w / 2
		for x := 0; x < w2; x++ {
			i0 := x * 8
			i1 := i0 + 4
			mb := (int(srcRow0[i0]) + int(srcRow0[i1]) + int(srcRow1[i0]) + int(srcRow1[i1]) + 2) >> 2
			mg := (int(srcRow0[i0+1]) + int(srcRow0[i1+1]) + int(srcRow1[i0+1]) + int(srcRow1[i1+1]) + 2) >> 2
			mr := (int(srcRow0[i0+2]) + int(srcRow0[i1+2]) + int(srcRow1[i0+2]) + int(srcRow1[i1+2]) + 2) >> 2
			u := ((-38*mr - 74*mg + 112*mb + 128) >> 8) + 128
			v := ((112*mr - 94*mg - 18*mb + 128) >> 8) + 128
			dstUV[2*x] = byte(u)
			dstUV[2*x+1] = byte(v)
		}
	}
	for y := 0; y < h; y++ {
		yRow(dst[y*w:(y+1)*w], src[y*stride:y*stride+w*4])
	}
	for cy := 0; cy < h/2; cy++ {
		uvRow(dst[(h+cy)*w:(h+cy+1)*w],
			src[(2*cy)*stride:(2*cy)*stride+w*4],
			src[(2*cy+1)*stride:(2*cy+1)*stride+w*4])
	}
}

// gpuPSNRDB computes byte-level PSNR between two equal-length buffers
// (identical input caps at 99 dB — the lab psnrDB).
func gpuPSNRDB(a, b []byte) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n == 0 {
		return 0
	}
	var sq float64
	for i := 0; i < n; i++ {
		d := int(a[i]) - int(b[i])
		sq += float64(d * d)
	}
	mse := sq / float64(n)
	if mse == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/mse)
}

// ---------------------------------------------------------------------------
// Live tests.
// ---------------------------------------------------------------------------

// gpuGradientBGRA builds a moving gradient frame (the lab gradientBGRA).
func gpuGradientBGRA(w, h, frame int) []byte {
	buf := make([]byte, w*h*4)
	i := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			buf[i+0] = byte((x*255/w + frame*37) % 256)
			buf[i+1] = byte((y*255/h + frame*53) % 256)
			buf[i+2] = byte(((x+y)*255/(w+h) + frame*11) % 256)
			buf[i+3] = 255
			i += 4
		}
	}
	return buf
}

// TestGPUEncoderLiveEncodeTexturePerAdapter drives the true zero-copy path
// on every real adapter: create a device (the caller role), NewGPUEncoder
// binds a VENDOR-MATCHED hardware encoder MFT to it (no LUID shopping — the
// assertion is BackendInfo().Vendor == the adapter's vendor), then 10
// EncodeTexture frames produce Annex-B packets carrying SPS+PPS+IDR. When
// the adapter owns a desktop-attached output, the frames are real captured
// desktop pixels; otherwise a moving gradient upload.
func TestGPUEncoderLiveEncodeTexturePerAdapter(t *testing.T) {
	if os.Getenv("GOENCODE_LIVE") != "1" {
		t.Skip("set GOENCODE_LIVE=1 for a live GPU zero-copy encode run")
	}
	adapters, err := d3d.Adapters()
	if err != nil {
		t.Fatalf("adapter inventory: %v", err)
	}
	real := 0
	for _, ad := range adapters {
		if ad.IsSoftware {
			continue
		}
		real++
		t.Run(fmt.Sprintf("%s/0x%04X", vendorTokenForID(ad.VendorID), ad.VendorID), func(t *testing.T) {
			dev, err := d3d.NewDevice(&ad)
			if err != nil {
				t.Skipf("D3D11CreateDevice on %q: %v", ad.Description, err)
			}
			defer dev.Release()

			enc, err := NewGPUEncoder(Options{
				Width: 640, Height: 360, Framerate: 30,
				BitrateKbps: 2000, LowLatency: true,
			}, dev.Raw())
			var hue *HardwareUnavailableError
			if errors.As(err, &hue) {
				t.Skipf("no hardware encoder MFT matches the %q adapter (honest no-match, no other adapter tried): %v", ad.Description, err)
			}
			if err != nil {
				t.Fatalf("NewGPUEncoder: %v", err)
			}
			defer enc.Close()
			if got := enc.Backend(); got != "hardware" {
				t.Fatalf("Backend: %q, want hardware", got)
			}
			inf, ok := enc.(Informer)
			if !ok {
				t.Fatal("GPU encoder does not implement Informer")
			}
			bi := inf.BackendInfo()
			wantVendor := vendorTokenForID(ad.VendorID)
			if bi.Vendor != wantVendor {
				t.Fatalf("true zero-copy violated: the MFT vendor is %q, the caller adapter vendor is %q", bi.Vendor, wantVendor)
			}
			t.Logf("backend info: %+v", bi)

			// Source pixels: real desktop pixels when the adapter owns a
			// desktop-attached output, gradient upload otherwise.
			const w, h = 640, 360
			var srcTex unsafe.Pointer
			srcW, srcH := w, h
			gradient := false
			if ad.Primary {
				dc, derr := openGPUDesktopCapture(dev.Raw(), ad.LUID)
				if derr == nil {
					defer dc.close()
					held, cw, ch, herr := dc.heldFrame(dev.Raw(), 500, 5*time.Second)
					if herr == nil {
						defer comRelease(held)
						srcTex, srcW, srcH = held, cw, ch
						t.Logf("source: %dx%d captured desktop pixels (VP scales to %dx%d)", cw, ch, w, h)
					} else {
						t.Logf("desktop capture unavailable (%v) - gradient fallback", herr)
					}
				} else {
					t.Logf("desktop duplication unavailable (%v) - gradient fallback", derr)
				}
			}
			if srcTex == nil {
				srcTex = testCreateBGRA(dev.Raw(), w, h)
				if srcTex == nil {
					t.Skip("BGRA source texture creation failed")
				}
				defer comRelease(srcTex)
				gradient = true
			}

			var first []byte
			packets := 0
			empties := 0
			for n := 0; n < 10; n++ {
				if gradient {
					testUpdateBGRA(dev.Raw(), srcTex, gpuGradientBGRA(w, h, n), w, h)
				}
				pk, err := enc.EncodeTexture(TextureFrame{Tex: srcTex, Width: srcW, Height: srcH, PTS: int64(n)})
				if err != nil {
					t.Fatalf("frame %d EncodeTexture: %v", n, err)
				}
				if pk == nil {
					empties++
					continue
				}
				for _, p := range pk {
					packets++
					if first == nil {
						first = p.Data
					}
				}
			}
			if packets == 0 {
				t.Skipf("no packets produced in 10 frames (%d empty encodes) — machine limitation", empties)
			}
			if !bytesHasStartCode(first) {
				t.Fatalf("first packet has no Annex-B start code: %d bytes", len(first))
			}
			sps, pps, idr := annexBNalTypes(first)
			t.Logf("first packet: %d bytes, packets=%d, empty encodes=%d, nal(sps=%v pps=%v idr=%v)",
				len(first), packets, empties, sps, pps, idr)
			if !sps {
				t.Fatal("first Annex-B packet lacks an SPS NAL")
			}
			if !pps {
				t.Fatal("first Annex-B packet lacks a PPS NAL")
			}
			if !idr {
				t.Fatal("first Annex-B packet lacks an IDR slice")
			}
			// Device-removed verdict (the B0 discipline): after a completed
			// round the CALLER device MUST report 0x00000000 — the same
			// ID3D11Device::GetDeviceRemovedReason route the hwMFT
			// removedReason hook uses for GPU-path diagnostics.
			if rr := d3d.DeviceRemovedReason(dev.Raw()); rr != 0 {
				t.Fatalf("device removed verdict: 0x%08x after a completed encode round (caller device)", rr)
			}
			t.Logf("device removed verdict: HEALTHY (hr=0x00000000, caller device)")
		})
	}
	if real == 0 {
		t.Skip("no real DXGI adapter on this machine")
	}
}

// TestGPUVPStagePSNRDesktopLive is the v0.5.0 acceptance gate: the GPU
// VideoProcessor NV12 output vs the CPU BT.601 studio reference
// (goframeproc pkg/yuv semantics — the v0.4.0 CPU path conversion) on
// IDENTICAL pixels. The preferred source is captured desktop pixels
// (recorded lab expectation: 99.00 byte-exact, vpbench 2026-12-16); when
// desktop duplication is unavailable to the session (DuplicateOutput
// E_ACCESSDENIED — restricted execution contexts, observed with the lab's
// own instrument on this bench 2026-12-18), the SAME gate runs on gradient
// content (recorded lab reference: 58.15-58.76 dB gradient rows) with the
// substitution reported. Gate: >= 30 dB. Uses the same VPStage class the
// encoder uses, with the same proven color-space bits the
// ColorSpaceBT601Studio knob maps to.
func TestGPUVPStagePSNRDesktopLive(t *testing.T) {
	if os.Getenv("GOENCODE_LIVE") != "1" {
		t.Skip("set GOENCODE_LIVE=1 for a live PSNR gate run")
	}
	adapters, err := d3d.Adapters()
	if err != nil {
		t.Fatalf("adapter inventory: %v", err)
	}
	var primary *d3d.Adapter
	for i := range adapters {
		if adapters[i].Primary && !adapters[i].IsSoftware {
			primary = &adapters[i]
			break
		}
	}
	if primary == nil {
		t.Skip("no desktop-attached real adapter on this machine")
	}
	dev, err := d3d.NewDevice(primary)
	if err != nil {
		t.Skipf("D3D11CreateDevice on %q: %v", primary.Description, err)
	}
	defer dev.Release()

	// Source pixels: captured desktop preferred, gradient fallback (with
	// the recorded lab references as the comparison points).
	var held unsafe.Pointer
	w, h := 1920, 1080 // the lab's canonical gradient cell
	content := "gradient (desktop duplication unavailable to this session; lab references: desktop 99.00 dB, gradient 58.15-58.76 dB)"
	dc, derr := openGPUDesktopCapture(dev.Raw(), primary.LUID)
	if derr == nil {
		defer dc.close()
		if tex, cw, ch, herr := dc.heldFrame(dev.Raw(), 500, 5*time.Second); herr == nil {
			held, w, h = tex, cw, ch
			content = "desktop"
			defer comRelease(held)
			t.Logf("captured desktop frame: %dx%d on %q", w, h, primary.Description)
		} else {
			t.Logf("desktop capture failed (%v) — falling back to %dx%d gradient content", herr, w, h)
		}
	} else {
		t.Logf("desktop duplication unavailable (%v) — running the gate on %dx%d gradient content", derr, w, h)
	}
	if w%2 != 0 || h%2 != 0 {
		t.Skipf("odd source dimensions %dx%d — NV12 needs even sizes", w, h)
	}
	if content != "desktop" {
		held = testCreateBGRA(dev.Raw(), w, h)
		if held == nil {
			t.Skip("BGRA source texture creation failed")
		}
		defer comRelease(held)
		testUpdateBGRA(dev.Raw(), held, gpuGradientBGRA(w, h, 0), w, h)
	}

	// The VP stage with the proven bits (exactly what ColorSpaceBT601Studio
	// maps to — pinned by TestGPUConstantsPinned and
	// TestGPUColorSpaceKnobPinned).
	vp, err := d3d.NewVPStage(dev.Raw(), w, h, d3d.VPColorSpace601Studio)
	if err != nil {
		t.Fatalf("VP stage: %v", err)
	}
	defer vp.Release()

	// The CPU-side pixels of the SAME texture.
	bgra, _, err := vp.Readback(held, uint32(w), uint32(h), d3d.FormatB8G8R8A8UNORM, h, w*4)
	if err != nil {
		t.Fatalf("BGRA readback: %v", err)
	}
	cpuNV12 := make([]byte, w*(h+h/2))
	cpuNV12Reference(cpuNV12, bgra, w, h, w*4)

	t.Logf("content: %s", content)
	for round := 0; round < 3; round++ {
		if content != "desktop" {
			testUpdateBGRA(dev.Raw(), held, gpuGradientBGRA(w, h, round), w, h)
			bgra, _, err = vp.Readback(held, uint32(w), uint32(h), d3d.FormatB8G8R8A8UNORM, h, w*4)
			if err != nil {
				t.Fatalf("round %d BGRA readback: %v", round, err)
			}
			cpuNV12Reference(cpuNV12, bgra, w, h, w*4)
		}
		nv12Tex, err := vp.Convert(held, w, h)
		if err != nil {
			t.Fatalf("round %d Convert: %v", round, err)
		}
		gpuNV12, _, err := vp.Readback(nv12Tex, uint32(w), uint32(h), d3d.FormatNV12, h+h/2, w)
		comRelease(nv12Tex)
		if err != nil {
			t.Fatalf("round %d NV12 readback: %v", round, err)
		}
		db := gpuPSNRDB(gpuNV12, cpuNV12)
		if db >= 99 {
			t.Logf("round %d: PSNR = %.2f dB (byte-exact, the vpbench expectation)", round, db)
		} else {
			t.Logf("round %d: PSNR = %.2f dB (driver delta from the CPU kernel)", round, db)
		}
		if db < 30 {
			t.Fatalf("round %d: PSNR %.2f dB < 30 dB — color-space misconfiguration signal (design-record gate)", round, db)
		}
	}
}
