//go:build windows && amd64

package goencode

import (
	"errors"
	"fmt"
	"log"
	"time"
	"unsafe"

	"github.com/shinkar94/goencode/internal/d3d"
	"github.com/shinkar94/goencode/internal/mf"
)

// GPU zero-copy backend (v0.5.0 Phase B, V2-HW-PATH-DESIGN.md §4b/§6): a
// hardware H.264 encoder MFT bound to the CALLER's D3D11 device, fed
// per-frame unique NV12 textures produced on that device by goencode's
// VideoProcessor stage. Ownership: release-after-submit (В4) — our refs
// drop right after ProcessInput; the MFT holds its own chain and D3D11
// defers destruction. Adapter is fixed by the caller device: vendor match
// before the first attach (Intel QSV poisoning discipline), no match =
// HardwareUnavailableError. Color space: Options.ColorSpace seam (В5).
// Ported from bench/hw-mft-lab (dxgi input mode).

// gpuCandidateQualifies decides whether a hardware encoder MFT activation
// with the given friendly name may be attached on the caller device's
// adapter: Store codec extensions never qualify (native fail-fast),
// unknown-vendor names never qualify and mismatched vendors never qualify —
// the GPU path REQUIRES the vendor match, because the first (and only)
// attach is on the caller's fixed adapter. Returns the matched PCI vendor
// ID.
func gpuCandidateQualifies(name string, adapterVendor uint32) (uint32, bool) {
	if isStoreCodecExtension(name) {
		return 0, false
	}
	v := vendorIDForName(name)
	if v == 0 || v != adapterVendor {
		return 0, false
	}
	return v, true
}

// gpuEncoder implements GPUEncoder over a caller-owned D3D11 device. The
// embedded hwMFT provides the pump, the flow gates, the output drain loop,
// the system-memory Encode path and the hardware Close discipline (its dev
// field stays nil — the caller's device is never released from here).
type gpuEncoder struct {
	*hwMFT
	dev     unsafe.Pointer // caller's ID3D11Device — opaque, NEVER released here
	adapter d3d.Adapter    // the probed adapter facts (vendor, LUID, desc)
	vp      *d3d.VPStage   // BGRA->NV12 VideoProcessor stage on dev

	// colorSpace records the knob the VP stage was built with (diagnostics).
	colorSpace ColorSpace

	// Test seams (nil in production — the hwMFT seam precedent):
	// convertTex replaces the VP conversion, wrapTex the surface-buffer
	// sample construction, releaseTex the texture-reference drop.
	convertTex func(f TextureFrame) (unsafe.Pointer, error)
	wrapTex    func(nv12 unsafe.Pointer, pts100ns, dur100ns int64) (*mf.Sample, error)
	releaseTex func(tex unsafe.Pointer)
}

var _ GPUEncoder = (*gpuEncoder)(nil)

// gpuBuildTarget is the windows/amd64 GPU builder behind gpuBuild:
// enumerate, skip Store extensions, vendor-match against the caller
// device's adapter, probe the device-manager handshake with a throwaway
// transform, then construct. Every failure returns a
// *HardwareUnavailableError — the GPU path never falls back and never
// shops for another adapter.
func gpuBuildTarget(opts Options, device unsafe.Pointer) (GPUEncoder, error) {
	mf.Startup()
	if !mf.Started() {
		return nil, hwUnavailablef(Probe(), "MFStartup failed")
	}

	// The adapter is fixed by the caller's device: probe it once. (The
	// probe route is IDXGIDevice::GetAdapter with the SDK-true IID; the
	// value the lab notes circulated matches no interface — see
	// internal/d3d video_windows.go.)
	ad, err := d3d.AdapterOfDevice(device)
	if err != nil {
		return nil, hwUnavailablef(Probe(), "caller device adapter probe: %v", err)
	}
	if ad.IsSoftware {
		return nil, hwUnavailablef(Probe(),
			"the caller device sits on the software adapter %q — no hardware encoder applies", ad.Description)
	}

	// Device manager over the CALLER's device (no new device is created —
	// that is the whole point of the zero-copy path).
	mgr, err := mf.NewDXGIDeviceManager(device)
	if err != nil {
		return nil, hwUnavailablef(Probe(), "device manager: %v", err)
	}
	mgrKept := false // ownership moves into the encoder on success
	defer func() {
		if !mgrKept {
			mgr.Release()
		}
	}()

	acts, actsArray, err := mf.EnumActivationsAlloc(
		&mf.CategoryVideoEncoder, mf.FlagHardware|mf.FlagAsyncMFT,
		&mf.RegisterTypeInfo{MajorType: mf.MediaTypeVideo, Subtype: mf.VideoFormatNV12},
		&mf.RegisterTypeInfo{MajorType: mf.MediaTypeVideo, Subtype: mf.VideoFormatH264})
	if err != nil {
		return nil, hwUnavailablef(Probe(), "MFTEnumEx(HW): %v", err)
	}
	// Every activation is released exactly once (consumed acts are cleared
	// from the pending set), and the array is freed (the hwProbeTarget
	// leak-free discipline).
	pending := make(map[unsafe.Pointer]bool, len(acts))
	for _, a := range acts {
		pending[a] = true
	}
	releaseRest := func() {
		for a := range pending {
			mf.Release(a)
		}
		pending = nil
		if actsArray != nil {
			mf.CoTaskMemFree(actsArray)
			actsArray = nil
		}
	}

	var cands []hwCandidate
	var det hwDetail
	for _, a := range acts {
		name, ok := mf.ActivationFriendlyName(a)
		if !ok || name == "" {
			det.addf("unnamed activation: skipped (no MFT_FRIENDLY_NAME_Attribute)")
			continue
		}
		v, ok := gpuCandidateQualifies(name, ad.VendorID)
		if !ok {
			switch {
			case isStoreCodecExtension(name):
				det.addf("%q: skipped (Store codec extension)", name)
			case vendorIDForName(name) == 0:
				det.addf("%q: skipped (unknown vendor — the GPU path requires the caller-adapter vendor match 0x%04X)", name, ad.VendorID)
			default:
				det.addf("%q: skipped (vendor %s != caller adapter vendor 0x%04X %q)", name, vendorTokenForID(vendorIDForName(name)), ad.VendorID, ad.Description)
			}
			continue
		}
		cands = append(cands, hwCandidate{act: a, name: name, vendor: v})
	}
	if len(cands) == 0 {
		releaseRest()
		return nil, &HardwareUnavailableError{Probe: Probe(), Detail: det.join() +
			fmt.Sprintf(" (caller device adapter: %q vendor 0x%04X LUID %08X-%08X — no hardware encoder MFT matches this adapter; no other adapter is tried)",
				ad.Description, ad.VendorID, ad.LUID.High, ad.LUID.Low)}
	}
	log.Printf("[goencode] gpu: %d vendor-matched candidate(s) for the caller adapter %q (0x%04X): %s",
		len(cands), ad.Description, ad.VendorID, hwCandidateNames(cands))

	fps := int64(opts.Framerate)
	if fps <= 0 {
		fps = 30
	}
	inMT, outMT, err := hwMediaTypes(opts, int(fps))
	if err != nil {
		releaseRest()
		return nil, hwUnavailablef(Probe(), "media types: %v", err)
	}
	defer inMT.Release()
	outMTKept := false // ownership moves into the encoder on success
	defer func() {
		if !outMTKept {
			outMT.Release()
		}
	}()

	// The VideoProcessor conversion stage on the caller's device (BT.601
	// studio bits — the Options.ColorSpace seam mapping, validated by
	// NewGPUEncoder).
	csBits, err := opts.ColorSpace.vpColorSpaceBits()
	if err != nil {
		releaseRest()
		return nil, err
	}
	vp, err := d3d.NewVPStage(device, opts.Width, opts.Height, csBits)
	if err != nil {
		releaseRest()
		return nil, hwUnavailablef(Probe(), "VideoProcessor stage: %v", err)
	}
	vpKept := false
	defer func() {
		if !vpKept {
			vp.Release()
		}
	}()

	for _, cand := range cands {
		e, err := gpuAttach(cand, opts, int(fps), device, ad, mgr, vp, inMT, outMT)
		if err == nil {
			mgrKept = true
			vpKept = true
			outMTKept = true
			delete(pending, cand.act) // consumed inside gpuAttach on success
			mf.Release(cand.act)
			releaseRest()
			log.Printf("[goencode] gpu encoder: %q vendor=%s on the caller device adapter LUID %08X-%08X (%s) - zero-copy VP %dx%d",
				cand.name, e.vendor, uint32(e.adapterLUID>>32), uint32(e.adapterLUID), e.devDesc, opts.Width, opts.Height)
			return e, nil
		}
		det.addf("%q @ caller adapter LUID %08X-%08X: %v", cand.name, ad.LUID.High, ad.LUID.Low, err)
	}
	releaseRest()
	return nil, &HardwareUnavailableError{Probe: Probe(), Detail: det.join()}
}

// gpuAttach probes one vendor-matched candidate on the caller's fixed
// adapter and, when the probe accepts, constructs the encoder there. The
// probe is a THROWAWAY activation with the full handshake (UnlockAsync ->
// SET_D3D_MANAGER(caller device) -> SetOutputType -> SetInputType) — the
// first attach on the caller adapter must be the right one, and here it is
// by construction (vendor match against the probed adapter). A failing
// probe is a final answer for this adapter: no fallback adapters are tried
// (fixed-adapter discipline). The final activation is retried because
// driver activations can be flaky right after a probe cycle (hw-mft-lab).
// On failure everything this function created is released (mgr, vp and
// outMT stay with the caller).
func gpuAttach(cand hwCandidate, opts Options, fps int, device unsafe.Pointer, ad d3d.Adapter, mgr *mf.DXGIDeviceManager, vp *d3d.VPStage, inMT, outMT *mf.MediaType) (*gpuEncoder, error) {
	// Probe: throwaway activation, full handshake on the caller device's
	// manager (the hw-mft-lab probe discipline).
	pt, perr := mf.NewTransformFromActivation(cand.act)
	if perr == nil {
		pt.UnlockAsync()
		pt.ProcessMessage(mf.MFTMessageSetD3DManager, uint64(uintptr(mgr.Raw())))
		if r := pt.SetOutputType(outMT); r != 0 {
			perr = fmt.Errorf("probe SetOutputType: hr=0x%08x", r)
		} else if r := pt.SetInputType(inMT); r != 0 {
			perr = fmt.Errorf("probe SetInputType: hr=0x%08x", r)
		}
		pt.Release()
	} else {
		perr = fmt.Errorf("probe activate: %w", perr)
	}
	if perr != nil {
		return nil, perr
	}

	// Final activation on the probed pairing (retried: driver activations
	// can return S_OK with a nil object right after a probe cycle).
	var t *mf.Transform
	var aerr error
	for attempt := 1; attempt <= hwActivateRetries; attempt++ {
		t, aerr = mf.NewTransformFromActivation(cand.act)
		if aerr == nil {
			break
		}
		if attempt < hwActivateRetries {
			time.Sleep(hwActivateRetryMS * time.Millisecond)
		}
	}
	if aerr != nil {
		return nil, fmt.Errorf("activate after %d attempts: %w", hwActivateRetries, aerr)
	}

	// The accepted handshake, this time on the kept transform.
	t.UnlockAsync()
	t.ProcessMessage(mf.MFTMessageSetD3DManager, uint64(uintptr(mgr.Raw())))
	if r := t.SetOutputType(outMT); r != 0 {
		t.Release()
		return nil, fmt.Errorf("SetOutputType(H264): hr=0x%08x", r)
	}
	if r := t.SetInputType(inMT); r != 0 {
		t.Release()
		return nil, fmt.Errorf("SetInputType(NV12): hr=0x%08x", r)
	}

	// LowLatency: CODECAPI_AVLowLatencyMode; a hardware MFT without
	// ICodecAPI keeps the default buffered pipeline (same as v0.4.0).
	if opts.LowLatency {
		if capi, qhr := t.CodecAPI(); qhr == 0 {
			hr := capi.SetLowLatencyMode(true)
			log.Printf("[goencode] gpu AVLowLatencyMode: SetValue hr=0x%08x", hr)
			capi.Release()
		} else {
			log.Printf("[goencode] gpu AVLowLatencyMode: ICodecAPI unavailable (hr=0x%08x) - buffered pipeline stays", qhr)
		}
	}

	// Second unlock flips dual-mode MFTs to the async event discipline.
	t.UnlockAsync()
	eg, qerr := t.QueryEventGenerator()
	if qerr != nil {
		t.Release()
		return nil, fmt.Errorf("QueryInterface(IMFMediaEventGenerator): %v", qerr)
	}

	hw := &hwMFT{
		t:       t,
		eg:      eg,
		fps:     int64(fps),
		backend: "hardware",
		// dev stays NIL: the device is the caller's — Close must not
		// release it (the manager keeps its own binding). The
		// removedReason hook below keeps the device-removal diagnostics
		// truthful by reading the CALLER's device instead.
		dev:         nil,
		mgr:         mgr,
		outMT:       outMT,
		vendor:      vendorTokenForID(cand.vendor),
		adapterLUID: ad.LUID.Uint64(),
		devDesc:     ad.Description,
		mftName:     cand.name,

		removedReason: func() uint32 {
			return d3d.DeviceRemovedReason(device)
		},

		needInputTick:  make(chan struct{}, 1),
		haveOutputTick: make(chan struct{}, 1),
		drained:        make(chan struct{}, 1),
		errCh:          make(chan error, 1),
		pumpDone:       make(chan struct{}),
	}
	e := &gpuEncoder{
		hwMFT:      hw,
		dev:        device,
		adapter:    ad,
		vp:         vp,
		colorSpace: opts.ColorSpace,
	}
	go hw.pump()

	// Streaming notifications (required for the encoder to start producing).
	t.ProcessMessage(mf.MFTMessageNotifyBeginStreaming, 0)
	t.ProcessMessage(mf.MFTMessageNotifyStartOfStreaming, 0)

	if info, r := t.GetOutputStreamInfo(); r == nil {
		hw.provides = info.Flags&mf.OutputStreamProvidesSamples != 0
		hw.outSize = info.Size
	}
	return e, nil
}

// convert runs the VP stage (test seam aware).
func (e *gpuEncoder) convert(f TextureFrame) (unsafe.Pointer, error) {
	if e.convertTex != nil {
		return e.convertTex(f)
	}
	return e.vp.Convert(f.Tex, f.Width, f.Height)
}

// wrap builds the per-frame sample over the fresh NV12 texture: one
// MFCreateDXGISurfaceBuffer (which AddRefs the texture) inside a fresh
// IMFSample (test seam aware). The sample owns the buffer reference; the
// caller's texture reference stays separate (release-after-submit).
func (e *gpuEncoder) wrap(nv12 unsafe.Pointer, pts100ns, dur100ns int64) (*mf.Sample, error) {
	if e.wrapTex != nil {
		return e.wrapTex(nv12, pts100ns, dur100ns)
	}
	buf, r := mf.CreateDXGISurfaceBuffer(&d3d.IIDID3D11Texture2D, nv12, 0, false)
	if r != 0 || buf == nil {
		return nil, fmt.Errorf("MFCreateDXGISurfaceBuffer: hr=0x%08x", r)
	}
	s, err := mf.NewSample()
	if err != nil {
		mf.Release(buf)
		return nil, err
	}
	s.AddBuffer(buf)
	mf.Release(buf) // the sample holds its own reference
	s.SetSampleTime(pts100ns)
	s.SetSampleDuration(dur100ns)
	return s, nil
}

// dropTex drops one of OUR texture references (test seam aware).
func (e *gpuEncoder) dropTex(tex unsafe.Pointer) {
	if tex == nil {
		return
	}
	if e.releaseTex != nil {
		e.releaseTex(tex)
		return
	}
	mf.Release(tex)
}

// EncodeTexture implements GPUEncoder: one resident BGRA frame in, NV12
// conversion on the GPU, submit, drain. Tex is read-only. Flow-controlled
// like Encode: one NeedInput signal per frame; the output drains until a
// packet emerges (nil, nil while the pipeline warms up).
func (e *gpuEncoder) EncodeTexture(f TextureFrame) ([]Packet, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.New("goencode: encoder closed")
	}
	if f.Tex == nil {
		return nil, errors.New("goencode: EncodeTexture: Tex must be a non-nil ID3D11Texture2D pointer")
	}
	if f.Width <= 0 || f.Height <= 0 || f.Width%2 != 0 || f.Height%2 != 0 {
		return nil, fmt.Errorf("goencode: EncodeTexture: frame size %dx%d must be positive and even", f.Width, f.Height)
	}
	if err := e.pumpFailureLocked(); err != nil {
		return nil, fmt.Errorf("goencode: hardware encoder event pump failed: %w", err)
	}

	// Flow gate: the MFT asks for the next input when its queue has room.
	if !e.waitSignal(&e.needInputCount, e.needInputTick, hwNeedInputTTL) {
		if err := e.pumpFailureLocked(); err != nil {
			return nil, fmt.Errorf("goencode: hardware encoder event pump failed: %w", err)
		}
		return nil, nil
	}
	// Mixed-path safety: if a system-memory Encode left an outstanding
	// sample (its next NeedInput is this one), drop our reference to it.
	// Pure texture-path encoders keep this nil throughout.
	e.releaseInFlight()

	nv12, err := e.convert(f)
	if err != nil {
		return nil, err
	}
	sample, err := e.wrap(nv12, f.PTS*tick100ns/e.fps, tick100ns/e.fps)
	if err != nil {
		e.dropTex(nv12)
		return nil, err
	}
	if err := e.submit(sample); err != nil {
		// The MFT rejected the sample: the MF buffer chain dies with it, so
		// both of our references (sample, texture) drop here.
		e.drop(sample)
		e.dropTex(nv12)
		return nil, err
	}
	e.drop(sample)  // the MFT holds its own reference
	e.dropTex(nv12) // В4 release-after-submit: D3D11 defers destruction until queued GPU work completes

	return e.drainUntilPacket(f.PTS)
}

// Close implements Encoder for the GPU path: the hardware wind-down runs
// first (drain -> NOTIFY_END_STREAMING -> pump sentinel/join -> transform
// release -> outstanding input reference -> output media type -> device
// manager — the v0.4.0 discipline), then the VP stage releases. The
// CALLER's D3D11 device is never released here.
func (e *gpuEncoder) Close() error {
	err := e.hwMFT.Close()
	if e.vp != nil {
		e.vp.Release()
		e.vp = nil
	}
	return err
}

// BackendInfo implements Informer: the matched caller-adapter facts with
// the zero-copy marker.
func (e *gpuEncoder) BackendInfo() BackendInfo {
	bi := e.hwMFT.BackendInfo()
	bi.Detail = fmt.Sprintf("%s (GPU zero-copy: VP BGRA->NV12 on the caller device)", bi.Detail)
	return bi
}
