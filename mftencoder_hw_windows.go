//go:build windows && amd64

package goencode

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/shinkar94/goencode/internal/d3d"
	"github.com/shinkar94/goencode/internal/mf"
)

// Hardware MFT backend (v0.4.0 Phase A): a hardware H.264 encoder MFT fed
// per-frame system-memory NV12 samples, on the adapter matched to the MFT
// vendor BEFORE any other attach. Every handshake step here is ported from
// the proven hw-mft-lab discipline (bench/hw-mft-lab/{hwencode,mfenum,d3d}.go):
//
//   - enumeration with MFT_ENUM_FLAG_HARDWARE|ASYNCMFT, NV12 -> H264, on the
//     correct video-encoder category (mf.CategoryVideoEncoder);
//   - Store codec extensions are skipped by friendly name (contains
//     "extension", case-insensitive): their activation fail-fasts natively
//     (0xc0000409 in msvpxenc.dll), uncapturable in-process;
//   - vendor adapter match before the FIRST attach: a failed foreign-adapter
//     attach answers MF_E_UNSUPPORTED_D3D_TYPE (0xc00d6d76) and poisons the
//     Intel QSV runtime per-process, so the first attach must be right;
//     unmatched adapters fall back foreign-first, primary last (documented
//     caveat);
//   - probe = throwaway activation + UnlockAsync + MFT_MESSAGE_SET_D3D_MANAGER
//   - SetOutputType(H264) + SetInputType(NV12) before committing;
//   - dual UnlockAsync (the second flips dual-mode MFTs to the async event
//     discipline), async event pump with NeedInput flow control;
//   - per-frame unique input samples: a fresh MFCreateMemoryBuffer copy per
//     frame, never rewritten; our Go-side reference is released when the
//     pump emits the NEXT NeedInput (bounds the live set to in-flight
//     frames) and any outstanding reference dies in Close after
//     NOTIFY_END_STREAMING + transform release;
//   - output read Lock2D-first with contiguous fallback;
//   - stream-change (0xC00D6D61) handling: requery stream info, reapply the
//     output type, retry next frame.
const (
	// hwActivateRetries bounds the final activation: driver activations can
	// return S_OK with a nil object right after a probe cycle (observed
	// once on QSV, hw-mft-lab 2026-12-16 sysmem run).
	hwActivateRetries = 4
	hwActivateRetryMS = 50
)

// orderAdapters orders the adapter inventory for the attach attempt: the
// vendor-matched adapters first (factory order), then the rest foreign
// adapters first and the primary (desktop-attached) adapter last — the
// documented fallback order with the Intel-poisoning caveat. Software
// adapters never attach.
func orderAdapters(adapters []d3d.Adapter, vendor uint32) []d3d.Adapter {
	var matched, rest []d3d.Adapter
	for _, a := range adapters {
		if a.IsSoftware {
			continue
		}
		if vendor != 0 && a.VendorID == vendor {
			matched = append(matched, a)
			continue
		}
		rest = append(rest, a)
	}
	sort.SliceStable(rest, func(i, j int) bool {
		if rest[i].Primary != rest[j].Primary {
			return !rest[i].Primary // primary last
		}
		return false
	})
	return append(matched, rest...)
}

// hwCandidate is one hardware encoder activation with its friendly-name
// facts (joined by name: V2 hardware activations expose no CLSID attribute
// on the proven OS build, so the name is the join key).
type hwCandidate struct {
	act    unsafe.Pointer
	name   string
	vendor uint32
}

// hwDetail accumulates the per-candidate failure lines for
// HardwareUnavailableError.Detail.
type hwDetail []string

func (d *hwDetail) addf(format string, args ...any) {
	*d = append(*d, fmt.Sprintf(format, args...))
}

// hwNeedInputTTL / hwHaveOutputTTL bound the Encode flow gates (vars so
// the flow tests can shorten them; values mirror the software consts).
var (
	hwNeedInputTTL  = needInputTTL
	hwHaveOutputTTL = haveOutputTTL
)

// hwMFT is the hardware backend: one async hardware encoder MFT on one
// vendor-matched adapter. The Encoder contract is served by the same
// low-latency one-packet-per-frame discipline as the software backend.
//
// Pump signals are outstanding-signal COUNTERS (needInputCount /
// haveOutputCount) woken by cap-1 tick channels, not channel tokens: an
// async hardware MFT can post HaveOutput twice before Encode reaches its
// select (SPS/PPS preamble output + first AU), and a cap-1 token channel
// would drop the second signal — leaving that output signaled-but-never-
// pulled, after which the MFT withholds NeedInput and the stream stalls
// silently. The counter is the truth; the tick is only a wake-up (a
// dropped tick is harmless, the waiter re-checks the counter after every
// wake and only sleeps when it observed the counter at zero).
//
// Test seams (nil in production): makeInputSample / submitInput / pull /
// releaseSample / refreshAndReapply default to the real Media Foundation
// implementations; the flow tests inject them to drive the state machine
// deterministically without COM (the hwBuild injection precedent).
type hwMFT struct {
	mu      sync.Mutex
	t       *mf.Transform
	eg      *mf.EventGenerator
	fps     int64
	backend string

	closed bool

	// Hardware facts (BackendInfo + lifetime).
	dev         *d3d.Device
	mgr         *mf.DXGIDeviceManager
	outMT       *mf.MediaType // kept for the stream-change reapply
	vendor      string
	adapterLUID uint64
	devDesc     string
	mftName     string

	// Input ownership: our reference to the outstanding input sample. The
	// MFT holds its own AddRef from ProcessInput; ours is released when the
	// pump announces the NEXT NeedInput (the previous frame is consumed),
	// and any leftover dies in Close. Nothing the MFT has seen is rewritten
	// (NewNV12Sample copies into a fresh buffer per frame).
	inFlight *mf.Sample

	// Output stream facts, refreshed on stream change.
	provides bool
	outSize  uint32

	// Outstanding pump signals (atomic counters) with cap-1 wake-up ticks.
	needInputCount  int32
	haveOutputCount int32
	needInputTick   chan struct{}
	haveOutputTick  chan struct{}
	drained         chan struct{}
	errCh           chan error
	pumpFailed      error // first pump error, surfaced forever after (mu-guarded)

	pumpDone chan struct{}
	// stopping is set by Close: the pump then exits at its next GetEvent
	// return without touching the counters.
	stopping atomic.Bool

	// Test seams (nil in production — see the type doc).
	makeInputSample   func(f Frame) (*mf.Sample, error)
	submitInput       func(s *mf.Sample) error
	pullFn            func(pts int64) ([]Packet, bool, error)
	releaseSample     func(s *mf.Sample)
	refreshAndReapply func() error
	// queueSentinel is the Close sentinel test seam (nil = the real
	// e.eg.QueueEvent(MEError); see sentinelHR) — the software seam
	// shape.
	queueSentinel func() uintptr

	// removedReason overrides the device-removed diagnostic source: the
	// GPU zero-copy path owns NO device (the caller's device flows in as
	// an opaque pointer, dev stays nil), so it hooks this to read
	// ID3D11Device::GetDeviceRemovedReason from the CALLER's device —
	// without the hook a caller-device removal would be reported as
	// 0x00000000 (alive) exactly when the truth matters. nil = the default
	// (the owned d3d.Device, nil-guarded).
	removedReason func() uint32
}

// hwProbeTarget is the windows/amd64 hardware builder behind hwProbeImpl:
// enumerate, skip Store extensions, match the vendor's adapter, probe the
// device-manager handshake with a throwaway transform, then construct.
// Every failure returns a *HardwareUnavailableError (auto mode treats any
// failure as "unprovable" and falls back to software).
func hwProbeTarget(opts Options) (Encoder, error) {
	mf.Startup()
	if !mf.Started() {
		return nil, hwUnavailablef(Probe(), "MFStartup failed")
	}

	acts, actsArray, err := mf.EnumActivationsAlloc(
		&mf.CategoryVideoEncoder, mf.FlagHardware|mf.FlagAsyncMFT,
		&mf.RegisterTypeInfo{MajorType: mf.MediaTypeVideo, Subtype: mf.VideoFormatNV12},
		&mf.RegisterTypeInfo{MajorType: mf.MediaTypeVideo, Subtype: mf.VideoFormatH264})
	if err != nil {
		return nil, hwUnavailablef(Probe(), "MFTEnumEx(HW): %v", err)
	}
	// Every activation is released exactly once (consumed acts are cleared
	// from the pending set), and the array is freed.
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
		if isStoreCodecExtension(name) {
			// Native fail-fast on activation: never activate.
			det.addf("%q: skipped (Store codec extension)", name)
			continue
		}
		cands = append(cands, hwCandidate{act: a, name: name, vendor: vendorIDForName(name)})
	}
	if len(cands) == 0 {
		releaseRest()
		return nil, &HardwareUnavailableError{Probe: Probe(), Detail: det.join()}
	}
	log.Printf("[goencode] hardware: %d candidate(s): %s", len(cands), hwCandidateNames(cands))

	fps := int64(opts.Framerate)
	if fps <= 0 {
		fps = 30
	}
	// Media types are adapter-independent — build them once before the
	// adapter probes (hw-mft-lab discipline).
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

	adapters, err := d3d.Adapters()
	if err != nil {
		releaseRest()
		return nil, hwUnavailablef(Probe(), "adapter inventory: %v", err)
	}

	for _, cand := range cands {
		for _, ad := range orderAdapters(adapters, cand.vendor) {
			e, err := hwAttach(cand, ad, opts, int(fps), inMT, outMT)
			if err == nil {
				outMTKept = true
				delete(pending, cand.act) // consumed inside hwAttach on success
				mf.Release(cand.act)
				releaseRest()
				log.Printf("[goencode] hardware encoder: %q vendor=%s adapter LUID %08X-%08X (%s)",
					cand.name, e.vendor, uint32(e.adapterLUID>>32), uint32(e.adapterLUID), e.devDesc)
				return e, nil
			}
			det.addf("%q @ LUID %08X-%08X: %v", cand.name,
				ad.LUID.High, ad.LUID.Low, err)
		}
	}
	releaseRest()
	return nil, &HardwareUnavailableError{Probe: Probe(), Detail: det.join()}
}

func (d hwDetail) join() string {
	if len(d) == 0 {
		return "no hardware candidate accepted the handshake"
	}
	return strings.Join(d, "; ")
}

func hwCandidateNames(cands []hwCandidate) string {
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}

func hwUnavailablef(p ProbeResult, format string, args ...any) error {
	return &HardwareUnavailableError{Probe: p, Detail: fmt.Sprintf(format, args...)}
}

// hwMediaTypes builds the NV12 input and H264 output media types with the
// same attribute set the software backend uses (bitrate mandatory —
// SetOutputType fails without MF_MT_AVG_BITRATE; baseline profile as a
// plain VT_UI4).
func hwMediaTypes(opts Options, fps int) (in *mf.MediaType, out *mf.MediaType, err error) {
	outMT, err := mf.NewMediaType()
	if err != nil {
		return nil, nil, err
	}
	outMT.SetVideoDefaults(&mf.VideoFormatH264, opts.Width, opts.Height, fps)
	bitrate := opts.BitrateKbps
	if bitrate <= 0 {
		bitrate = opts.Width * opts.Height * fps * 7 / 100_000
		if bitrate < 1 {
			bitrate = 1
		}
	}
	outMT.SetUINT32(&mf.MTAvgBitrate, uint32(bitrate*1000))
	outMT.SetUINT32(&mf.MTMpeg2Profile, h264ProfileBaseline)
	outMT.SetUINT32(&mf.MTFixedSizeSamples, 1)
	outMT.SetUINT32(&mf.MTAllSamplesIndependent, 1)

	inMT, err := mf.NewMediaType()
	if err != nil {
		outMT.Release()
		return nil, nil, err
	}
	inMT.SetVideoDefaults(&mf.VideoFormatNV12, opts.Width, opts.Height, fps)
	inMT.SetUINT32(&mf.MTFixedSizeSamples, 1)
	inMT.SetUINT32(&mf.MTAllSamplesIndependent, 1)
	return inMT, outMT, nil
}

// hwAttach probes one candidate on one adapter and, when the probe accepts,
// constructs the encoder there. The probe is a THROWAWAY activation with
// the full handshake (UnlockAsync -> SET_D3D_MANAGER -> SetOutputType ->
// SetInputType) BEFORE any other attach; the final activation is retried
// because driver activations can be flaky right after a probe cycle.
// On failure everything this function created is released (outMT stays
// with the caller).
func hwAttach(cand hwCandidate, ad d3d.Adapter, opts Options, fps int, inMT, outMT *mf.MediaType) (*hwMFT, error) {
	dev, err := d3d.NewDevice(&ad)
	if err != nil {
		return nil, fmt.Errorf("D3D11CreateDevice: %w", err)
	}
	mgr, err := mf.NewDXGIDeviceManager(dev.Raw())
	if err != nil {
		dev.Release()
		return nil, fmt.Errorf("device manager: %w", err)
	}
	closePair := func() {
		mgr.Release()
		dev.Release()
	}

	// Probe: throwaway activation, full handshake (the first attach on
	// this adapter must be the right one — see the package discipline).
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
		closePair()
		return nil, perr
	}

	// Final activation on the probed adapter.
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
		closePair()
		return nil, fmt.Errorf("activate after %d attempts: %w", hwActivateRetries, aerr)
	}

	// The accepted handshake, this time on the kept transform.
	t.UnlockAsync()
	t.ProcessMessage(mf.MFTMessageSetD3DManager, uint64(uintptr(mgr.Raw())))
	if r := t.SetOutputType(outMT); r != 0 {
		t.Release()
		closePair()
		return nil, fmt.Errorf("SetOutputType(H264): hr=0x%08x", r)
	}
	if r := t.SetInputType(inMT); r != 0 {
		t.Release()
		closePair()
		return nil, fmt.Errorf("SetInputType(NV12): hr=0x%08x", r)
	}

	// LowLatency: CODECAPI_AVLowLatencyMode; a hardware MFT without
	// ICodecAPI keeps the default buffered pipeline (same as software).
	if opts.LowLatency {
		if capi, qhr := t.CodecAPI(); qhr == 0 {
			hr := capi.SetLowLatencyMode(true)
			log.Printf("[goencode] hw AVLowLatencyMode: SetValue hr=0x%08x", hr)
			capi.Release()
		} else {
			log.Printf("[goencode] hw AVLowLatencyMode: ICodecAPI unavailable (hr=0x%08x) - buffered pipeline stays", qhr)
		}
	}

	// Second unlock flips dual-mode MFTs to the async event discipline;
	// hardware encoder MFTs are driven by the event pump from here on.
	t.UnlockAsync()
	eg, qerr := t.QueryEventGenerator()
	if qerr != nil {
		t.Release()
		closePair()
		return nil, fmt.Errorf("QueryInterface(IMFMediaEventGenerator): %v", qerr)
	}

	e := &hwMFT{
		t:           t,
		eg:          eg,
		fps:         int64(fps),
		backend:     "hardware",
		dev:         dev,
		mgr:         mgr,
		outMT:       outMT,
		vendor:      vendorTokenForID(cand.vendor),
		adapterLUID: ad.LUID.Uint64(),
		devDesc:     dev.Description(),
		mftName:     cand.name,

		needInputTick:  make(chan struct{}, 1),
		haveOutputTick: make(chan struct{}, 1),
		drained:        make(chan struct{}, 1),
		errCh:          make(chan error, 1),
		pumpDone:       make(chan struct{}),
	}
	go e.pump()

	// Streaming notifications (required for the encoder to start producing).
	t.ProcessMessage(mf.MFTMessageNotifyBeginStreaming, 0)
	t.ProcessMessage(mf.MFTMessageNotifyStartOfStreaming, 0)

	if info, r := t.GetOutputStreamInfo(); r == nil {
		e.provides = info.Flags&mf.OutputStreamProvidesSamples != 0
		e.outSize = info.Size
	}
	return e, nil
}

// signal raises the wake-up tick for a counter the pump just incremented.
// The tick may coalesce (cap-1, non-blocking send) — the counter is the
// truth, the tick only wakes the waiter, who re-checks the counter after
// every wake.
func signal(cnt *int32, tick chan struct{}) {
	atomic.AddInt32(cnt, 1)
	select {
	case tick <- struct{}{}:
	default:
	}
}

// waitSignal consumes one outstanding signal, bounded by ttl: returns true
// when a signal was consumed, false on timeout. Called with mu held (the
// pump only touches the counter and the tick, never the mutex).
func (e *hwMFT) waitSignal(cnt *int32, tick <-chan struct{}, ttl time.Duration) bool {
	deadline := time.Now().Add(ttl)
	for {
		if atomic.LoadInt32(cnt) > 0 {
			atomic.AddInt32(cnt, -1)
			return true
		}
		remain := time.Until(deadline)
		if remain <= 0 {
			return false
		}
		select {
		case <-tick:
		case <-time.After(remain):
			// A signal may have raced the timeout fire: one last check.
			if atomic.LoadInt32(cnt) > 0 {
				atomic.AddInt32(cnt, -1)
				return true
			}
			return false
		}
	}
}

// pumpFailureLocked lifts the pump's first error (non-blocking). The error
// is stored so every later Encode and the Close report it too — after
// pump death the gates can never re-arm, and without this a hardware
// failure would surface as an endless clean-looking zero-packet stream.
// Called with mu held; the pump never touches the field.
func (e *hwMFT) pumpFailureLocked() error {
	if e.pumpFailed != nil {
		return e.pumpFailed
	}
	if e.errCh == nil {
		return nil
	}
	select {
	case err := <-e.errCh:
		e.pumpFailed = err
		return err
	default:
		return nil
	}
}

// pump drives the async MFT event loop until Close sets stopping (then it
// exits without touching the counters; the MFT is released only after this
// goroutine has joined).
func (e *hwMFT) pump() {
	defer close(e.pumpDone)
	for {
		typ, _, err := e.eg.GetEvent(0) // blocking
		if e.stopping.Load() {
			return
		}
		if err != nil {
			select {
			case e.errCh <- err:
			default:
			}
			return
		}
		switch typ {
		case mf.METransformNeedInput:
			signal(&e.needInputCount, e.needInputTick)
		case mf.METransformHaveOutput:
			signal(&e.haveOutputCount, e.haveOutputTick)
		case mf.METransformDrainComplete:
			select {
			case e.drained <- struct{}{}:
			default:
			}
		}
	}
}

// drop releases one sample reference (test seam aware). Called with mu
// held.
func (e *hwMFT) drop(s *mf.Sample) {
	if s == nil {
		return
	}
	if e.releaseSample != nil {
		e.releaseSample(s)
		return
	}
	s.Release()
}

// releaseInFlight drops our reference to the outstanding input sample.
// Called with mu held; the pump never touches the field, so this is
// race-free under the Encode/Close mutex.
func (e *hwMFT) releaseInFlight() {
	if e.inFlight != nil {
		e.drop(e.inFlight)
		e.inFlight = nil
	}
}

// newInputSample builds one per-frame input sample (test seam aware).
func (e *hwMFT) newInputSample(f Frame) (*mf.Sample, error) {
	if e.makeInputSample != nil {
		return e.makeInputSample(f)
	}
	return mf.NewNV12Sample(f.Data, f.PTS*tick100ns/e.fps, tick100ns/e.fps)
}

// removedReasonNow surfaces the device-removed diagnostic through the
// hook (the GPU path reads the CALLER's device), defaulting to the owned
// d3d.Device (nil-guarded to 0).
func (e *hwMFT) removedReasonNow() uint32 {
	if e.removedReason != nil {
		return e.removedReason()
	}
	return e.dev.RemovedReason()
}

// submit submits one input sample (test seam aware).
func (e *hwMFT) submit(s *mf.Sample) error {
	if e.submitInput != nil {
		return e.submitInput(s)
	}
	if err := e.t.ProcessInput(s); err != nil {
		return fmt.Errorf("ProcessInput: %w (deviceRemovedReason=0x%08x)", err, e.removedReasonNow())
	}
	return nil
}

// pull drains one output attempt (test seam aware).
func (e *hwMFT) pull(pts int64) ([]Packet, bool, error) {
	if e.pullFn != nil {
		return e.pullFn(pts)
	}
	return e.pullOutput(pts)
}

// sentinelHR queues the synthetic MEError that wakes the pump's blocking
// GetEvent at Close: the injected seam in tests, the real QueueEvent on
// the event generator in production, 0 (success) when there is no
// generator at all (fakes with nil eg). Returns the QueueEvent HRESULT.
func (e *hwMFT) sentinelHR() uintptr {
	if e.queueSentinel != nil {
		return e.queueSentinel()
	}
	if e.eg != nil {
		return e.eg.QueueEvent(mf.MEError, &mf.GUIDNull, 0)
	}
	return 0
}

// Encode implements Encoder. Flow-controlled: one NeedInput signal per
// submitted frame, so the MFT is never over-fed. The previous frame's
// input sample is released exactly when the next NeedInput arrives.
func (e *hwMFT) Encode(f Frame) ([]Packet, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.New("goencode: encoder closed")
	}
	if len(f.Data) < f.Stride*f.Height+f.Stride*(f.Height/2) {
		return nil, errors.New("goencode: NV12 buffer too small")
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
	// The NEXT NeedInput means the previous frame's sample is consumed:
	// drop our reference (the MFT holds its own AddRef from ProcessInput).
	e.releaseInFlight()

	sample, err := e.newInputSample(f)
	if err != nil {
		return nil, err
	}
	if err := e.submit(sample); err != nil {
		e.drop(sample)
		return nil, err
	}
	e.inFlight = sample // our reference: released at the next NeedInput or in Close

	return e.drainUntilPacket(f.PTS)
}

// drainUntilPacket drains outputs until one packet emerges: an async
// hardware encoder can post HaveOutput ahead of a ready access unit
// (ProcessOutput answers NEED_MORE_INPUT) and queue further outputs — it
// will not re-arm METransformNeedInput until every signaled output has been
// pulled (the lab pulls on every HaveOutput event). The counter makes this
// safe against coalescing: every HaveOutput increments it, every
// consumption here is followed by exactly one pull attempt, so no signaled
// output is ever left unpulled. Returns (nil, nil) at the HaveOutput TTL —
// the packet arrives on the next Encode/EncodeTexture call. Shared by the
// system-memory Encode path and the GPU EncodeTexture path. Called with mu
// held.
func (e *hwMFT) drainUntilPacket(pts int64) ([]Packet, error) {
	deadline := time.Now().Add(hwHaveOutputTTL)
	for {
		if !e.waitSignal(&e.haveOutputCount, e.haveOutputTick, time.Until(deadline)) {
			if err := e.pumpFailureLocked(); err != nil {
				return nil, fmt.Errorf("goencode: hardware encoder event pump failed: %w", err)
			}
			return nil, nil // the packet arrives on the next Encode call
		}
		pkts, retry, err := e.pull(pts)
		if err != nil {
			return nil, err
		}
		if !retry {
			return pkts, nil
		}
		if time.Now().After(deadline) {
			return nil, nil
		}
	}
}

// pullOutput drains one encoded access unit. retry=true means "keep
// waiting for the next HaveOutput" (pipeline warm-up or handled dynamic
// format change). Called with mu held.
func (e *hwMFT) pullOutput(pts int64) ([]Packet, bool, error) {
	var out *mf.Sample
	if !e.provides {
		// Caller-allocated output (required for non-PROVIDES streams):
		// one empty sample carrying a fresh buffer.
		s, serr := mf.NewSample()
		if serr != nil {
			return nil, false, serr
		}
		out = s
		defer out.Release()
		buf, r := mf.CreateMemoryBuffer(maxU32(e.outSize, 1<<16))
		if r != 0 {
			return nil, false, mf.HResult(r)
		}
		out.AddBuffer(buf)
		defer mf.Release(buf)
	}
	mftSample, status, err := e.t.ProcessOutputSample(out)
	if err != nil {
		if mftSample != nil {
			mftSample.Release()
		}
		return e.handleOutputError(err)
	}
	_ = status

	read := mftSample
	if read == nil {
		read = out
	}
	var data []byte
	if read != nil {
		// Lock2D-first read: hardware output buffers can be 2D-backed;
		// ordinary memory buffers take the contiguous fallback inside.
		data, err = mf.SampleBytes2D(read)
	} else {
		err = errors.New("ProcessOutput returned no sample")
	}
	if mftSample != nil {
		mftSample.Release()
	}
	if err != nil {
		// The error carries the buffer classification (2D QI result,
		// Lock2D hr/scanline/pitch, contiguous Lock maxLen) — log it once
		// so a recurrence leaves a driver-behavior record.
		log.Printf("[goencode] hw output read failed: %v", err)
		return nil, false, err
	}
	return []Packet{{
		Data:     data,
		Keyframe: annexBHasKeyframe(data),
		PTS:      pts,
	}}, false, nil
}

// refreshAndReapplyReal requeries the stream info and reapplies the kept
// output type after MF_E_TRANSFORM_STREAM_CHANGE (hw-mft-lab discipline).
func (e *hwMFT) refreshAndReapplyReal() error {
	if info, r := e.t.GetOutputStreamInfo(); r == nil {
		e.provides = info.Flags&mf.OutputStreamProvidesSamples != 0
		e.outSize = info.Size
	}
	if r := e.t.SetOutputType(e.outMT); r != 0 {
		return fmt.Errorf("SetOutputType after stream change: hr=0x%08x", r)
	}
	return nil
}

// handleOutputError maps ProcessOutput failures: pipeline warm-up and the
// async dynamic format change are retryable (retry=true — the Encode loop
// keeps waiting for the next HaveOutput), everything else surfaces with
// the device removed reason. Called with mu held.
func (e *hwMFT) handleOutputError(err error) ([]Packet, bool, error) {
	var hr mf.HResult
	if errors.As(err, &hr) {
		switch uint64(hr) {
		case mf.MFETransformNeedMoreInput:
			return nil, true, nil
		case mf.MFETransformStreamChange:
			reapply := e.refreshAndReapplyReal
			if e.refreshAndReapply != nil {
				reapply = e.refreshAndReapply
			}
			if rerr := reapply(); rerr != nil {
				return nil, false, rerr
			}
			return nil, true, nil
		}
	}
	return nil, false, fmt.Errorf("ProcessOutput: %w (deviceRemovedReason=0x%08x)", err, e.removedReasonNow())
}

// Close implements Encoder: drains the MFT, notifies end of streaming
// (BEFORE anything is released — the encoder winds down while its input
// buffers still live), stops and joins the pump, releases the transform,
// then the outstanding input reference, the kept output media type, the
// device manager and the device. A recorded pump failure is reported
// instead of a silent success; a pump that did not exit after the
// sentinel keeps the intentional-leak path and the returned error wraps
// ErrLeaked. The nil guards keep a never-attached encoder (zero value,
// flow tests) closeable.
func (e *hwMFT) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.mu.Unlock()

	if e.t != nil {
		e.t.ProcessMessage(mf.MFTMessageCommandDrain, 0)
	}
	if e.pumpDone != nil {
		select {
		case <-e.drained:
		case <-time.After(drainTTL):
		}
		if e.t != nil {
			e.t.ProcessMessage(mf.MFTMessageNotifyEndStreaming, 0)
		}

		// Sentinel-stop the pump: a synthetic MEError wakes its blocking
		// GetEvent and the stopping flag makes it return immediately.
		e.stopping.Store(true)
		qhr := e.sentinelHR()
		pumpExited := false
		select {
		case <-e.pumpDone:
			pumpExited = true
		case <-time.After(pumpJoinTTL):
		}
		if pumpJoinMustLeak(qhr, pumpExited) {
			// Leak-not-crash: never release the MFT/event-generator references
			// under a live pump. The outstanding input sample is safe to
			// release (the pump never touches it).
			log.Printf("[goencode] hw Close: event pump did not exit (QueueEvent hr=0x%08x) - leaking MFT/device references instead of releasing under a live pump", qhr)
			e.mu.Lock()
			e.releaseInFlight()
			perr := e.pumpFailureLocked()
			e.mu.Unlock()
			if perr != nil {
				return fmt.Errorf("%w (recorded pump error: %w)", ErrLeaked, perr)
			}
			return ErrLeaked
		}
	}

	if e.eg != nil {
		e.eg.Release()
	}
	if e.t != nil {
		e.t.Release()
	}
	e.mu.Lock()
	e.releaseInFlight()
	perr := e.pumpFailureLocked()
	e.mu.Unlock()
	if e.outMT != nil {
		e.outMT.Release()
	}
	if e.mgr != nil {
		e.mgr.Release()
	}
	if e.dev != nil {
		e.dev.Release()
	}
	if perr != nil {
		return fmt.Errorf("goencode: hardware encoder event pump failed: %w", perr)
	}
	return nil
}

// Backend implements Encoder.
func (e *hwMFT) Backend() string { return e.backend }

// BackendInfo implements Informer: the vendor and adapter LUID of the
// matched adapter, with the encoder MFT's friendly name.
func (e *hwMFT) BackendInfo() BackendInfo {
	return BackendInfo{
		Backend:     e.backend,
		Vendor:      e.vendor,
		AdapterLUID: e.adapterLUID,
		Detail: fmt.Sprintf("%s (%s, adapter LUID %08X-%08X)",
			e.mftName, e.devDesc, uint32(e.adapterLUID>>32), uint32(e.adapterLUID)),
	}
}
