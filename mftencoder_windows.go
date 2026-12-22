//go:build windows && (386 || amd64)

package goencode

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shinkar94/goencode/internal/mf"
)

// softwareMFT is the v1 backend: the Microsoft H.264 encoder MFT
// (CLSID activation, MFTEnumEx fallback). Async MFTs are driven by a pump
// goroutine over IMFMediaEventGenerator; sync MFTs by ProcessOutput polling.
const (
	needInputTTL  = 5 * time.Second
	haveOutputTTL = 2 * time.Second
)

// drainTTL and pumpJoinTTL bound the Close drain and pump-join waits
// (vars so the tests can shorten them — the hwNeedInputTTL var-seam
// precedent; values unchanged).
var (
	drainTTL = 2 * time.Second
	// pumpJoinTTL bounds the wait for the pump to leave its blocking
	// GetEvent after the Close sentinel (stopping + synthetic MEError).
	pumpJoinTTL = 2 * time.Second
)

// pumpJoinMustLeak reports whether Close must keep the intentional-leak
// path: the only condition that makes releasing unsafe is a pump that was
// not observed to exit. A failed sentinel QueueEvent no longer matters
// once the pump has joined — the pump died on its own, and the failed
// sentinel is then cosmetic (the broken generator that killed the pump
// also fails the queue call).
func pumpJoinMustLeak(qhr uintptr, pumpExited bool) bool { return !pumpExited }

// h264ProfileBaseline is eAVEncH264VProfile_Base (um/codecapi.h): the
// MF_MT_MPEG2_PROFILE value for the output type. The attribute is a plain
// VT_UI4 enum — the MFT reads it with IMFAttributes::GetUINT32.
const h264ProfileBaseline = 66

type softwareMFT struct {
	mu      sync.Mutex
	t       *mf.Transform
	eg      *mf.EventGenerator // non-nil in async mode
	async   bool
	fps     int64
	backend string

	closed bool

	staged uint8 // first-encode stage markers (386 crash localization; bit0 sample, bit1 input, bit2 output, bit3 bytes)

	needInput  chan struct{}
	haveOutput chan struct{}
	drained    chan struct{}
	errCh      chan error

	pumpDone chan struct{}
	// stopping is set by Close: the pump then exits at its next GetEvent
	// return without touching the channels.
	stopping atomic.Bool

	// queueSentinel is the Close sentinel test seam (nil = the real
	// e.eg.QueueEvent(MEError); see sentinelHR).
	queueSentinel func() uintptr

	// pumpFailed is the pump's first error, surfaced forever after
	// (mu-guarded — see pumpFailureLocked).
	pumpFailed error
}

// sentinelHR queues the synthetic MEError that wakes the pump's blocking
// GetEvent at Close: the injected seam in tests, the real QueueEvent on
// the event generator in production, 0 (success) when there is no
// generator at all (fakes with nil eg). Returns the QueueEvent HRESULT.
func (e *softwareMFT) sentinelHR() uintptr {
	if e.queueSentinel != nil {
		return e.queueSentinel()
	}
	if e.eg != nil {
		return e.eg.QueueEvent(mf.MEError, &mf.GUIDNull, 0)
	}
	return 0
}

// pumpFailureLocked lifts the pump's first error (non-blocking), the
// mirror of the hardware backend's: the error is stored so every later
// Encode and Close report it too — after pump death the gates can never
// re-arm, and without this a failure would surface as an endless
// clean-looking zero-packet stream. Called with mu held; the pump never
// touches the field.
func (e *softwareMFT) pumpFailureLocked() error {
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

const (
	tick100ns = 10_000_000 // one second in 100 ns units
)

func newSoftwareMFT(opts Options) (*softwareMFT, error) {
	mf.Startup()
	if !mf.Started() {
		return nil, errors.New("goencode: MFStartup failed")
	}

	t, err := newSoftwareTransform()
	if err != nil {
		return nil, err
	}

	// Dual-mode MFTs reject SetOutputType while locked — unlock first.
	t.UnlockAsync()
	fps := int64(opts.Framerate)
	if fps <= 0 {
		fps = 30
	}
	e := &softwareMFT{t: t, fps: fps, backend: "software"}

	outMT, err := mf.NewMediaType()
	if err != nil {
		return nil, err
	}
	defer outMT.Release()
	outMT.SetVideoDefaults(&mf.VideoFormatH264, opts.Width, opts.Height, int(fps))
	// MF_MT_AVG_BITRATE is mandatory: without it SetOutputType fails with
	// E_FAIL (the MFT has no default). Fallback ≈ 0.07 bits per pixel.
	bitrate := opts.BitrateKbps
	if bitrate <= 0 {
		bitrate = opts.Width * opts.Height * int(fps) * 7 / 100_000
		if bitrate < 1 {
			bitrate = 1
		}
	}
	outMT.SetUINT32(&mf.MTAvgBitrate, uint32(bitrate*1000))
	outMT.SetUINT32(&mf.MTMpeg2Profile, h264ProfileBaseline)
	outMT.SetUINT32(&mf.MTFixedSizeSamples, 1)
	outMT.SetUINT32(&mf.MTAllSamplesIndependent, 1)
	if r := t.SetOutputType(outMT); r != 0 {
		return nil, fmt.Errorf("SetOutputType: hr=0x%08x", r)
	}

	inMT, err := mf.NewMediaType()
	if err != nil {
		return nil, err
	}
	defer inMT.Release()
	inMT.SetVideoDefaults(&mf.VideoFormatNV12, opts.Width, opts.Height, int(fps))
	inMT.SetUINT32(&mf.MTFixedSizeSamples, 1)
	inMT.SetUINT32(&mf.MTAllSamplesIndependent, 1)
	if r := t.SetInputType(inMT); r != 0 {
		return nil, fmt.Errorf("SetInputType: hr=0x%08x", r)
	}

	// LowLatency: CODECAPI_AVLowLatencyMode on the encoder MFT. A hardware
	// MFT may not expose ICodecAPI — on failure keep the default buffered
	// pipeline.
	if opts.LowLatency {
		if capi, qhr := t.CodecAPI(); qhr == 0 {
			sup := capi.IsSupported(&mf.CODECAPIAVLowLatencyMode)
			hr := capi.SetLowLatencyMode(true)
			vt, val, ghr := capi.GetLowLatencyMode()
			log.Printf("[goencode] AVLowLatencyMode: IsSupported hr=0x%08x, SetValue hr=0x%08x, GetValue hr=0x%08x vt=%d val=0x%04x",
				sup, hr, ghr, vt, val)
			capi.Release()
		} else {
			log.Printf("[goencode] AVLowLatencyMode: ICodecAPI unavailable (hr=0x%08x) — buffered pipeline stays", qhr)
		}
	}

	// Second unlock flips dual-mode MFTs to the async event discipline.
	t.UnlockAsync()
	if eg, qerr := t.QueryEventGenerator(); qerr == nil {
		e.eg = eg
		e.async = true
		// The pump channels exist only in async mode; sync machines keep
		// them nil (unchanged behavior).
		e.needInput = make(chan struct{}, 1)
		e.haveOutput = make(chan struct{}, 1)
		e.drained = make(chan struct{}, 1)
		e.errCh = make(chan error, 1)
		e.pumpDone = make(chan struct{})
		go e.pump()
	}

	// Streaming notifications (required for the encoder to start producing).
	t.ProcessMessage(mf.MFTMessageNotifyBeginStreaming, 0)
	t.ProcessMessage(mf.MFTMessageNotifyStartOfStreaming, 0)
	return e, nil
}

// newSoftwareTransform creates the encoder MFT: CLSID first (robust on
// hardened images), MFTEnumEx activation as fallback.
func newSoftwareTransform() (*mf.Transform, error) {
	if t, err := mf.CreateTransformFromCLSID(&mf.CLSIDMicrosoftH264EncoderMFT); err == nil {
		return t, nil
	}
	in := mf.RegisterTypeInfo{MajorType: mf.MediaTypeVideo, Subtype: mf.VideoFormatNV12}
	out := mf.RegisterTypeInfo{MajorType: mf.MediaTypeVideo, Subtype: mf.VideoFormatH264}
	acts, err := mf.EnumActivations(&mf.CategoryVideoEncoder, mf.FlagSyncMFT|mf.FlagAsyncMFT|mf.FlagLocalMFT|mf.FlagSortAndFilter, &in, &out)
	if err != nil {
		return nil, err
	}
	var last error
	for i, a := range acts {
		t, err := mf.CreateTransformFromActivation(a) // releases a
		if err == nil {
			for _, rest := range acts[i+1:] {
				mf.Release(rest)
			}
			return t, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("no software H.264 encoder MFT registered")
	}
	return nil, last
}

// pump drives the async MFT event loop until the generator stops
// delivering events, or until Close sets stopping (then it exits without
// touching the channels; the MFT is released only after this goroutine
// has joined).
func (e *softwareMFT) pump() {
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
			select {
			case e.needInput <- struct{}{}:
			default:
			}
		case mf.METransformHaveOutput:
			select {
			case e.haveOutput <- struct{}{}:
			default:
			}
		case mf.METransformDrainComplete:
			select {
			case e.drained <- struct{}{}:
			default:
			}
		}
	}
}

// Encode implements Encoder.
func (e *softwareMFT) Encode(f Frame) ([]Packet, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.New("goencode: encoder closed")
	}
	if len(f.Data) < f.Stride*f.Height+f.Stride*(f.Height/2) {
		return nil, errors.New("goencode: NV12 buffer too small")
	}
	if err := e.pumpFailureLocked(); err != nil {
		return nil, fmt.Errorf("goencode: software encoder event pump failed: %w", err)
	}

	sample, err := mf.NewNV12Sample(f.Data, f.PTS*tick100ns/e.fps, tick100ns/e.fps)
	if err != nil {
		return nil, err
	}
	if e.staged&1 == 0 {
		e.staged |= 1
		log.Printf("[goencode] stage sample: ok (%d B NV12)", len(f.Data))
	}
	if err := e.t.ProcessInput(sample); err != nil {
		sample.Release()
		return nil, fmt.Errorf("ProcessInput: %w", err)
	}
	sample.Release() // the MFT holds its own reference
	if e.staged&2 == 0 {
		e.staged |= 2
		log.Printf("[goencode] stage input: accepted")
	}

	if e.async {
		// Async MFT: pull the encoded output (answers per frame in
		// low-latency mode; a timeout means the packet arrives next call).
		select {
		case <-e.haveOutput:
		case <-time.After(haveOutputTTL):
			if err := e.pumpFailureLocked(); err != nil {
				return nil, fmt.Errorf("goencode: software encoder event pump failed: %w", err)
			}
			return nil, nil
		}
	}

	out, err := mf.NewSample()
	if err != nil {
		return nil, err
	}
	defer out.Release()
	info, err := e.t.GetOutputStreamInfo()
	if err != nil {
		return nil, err
	}
	buf, r := mf.CreateMemoryBuffer(maxU32(info.Size, 1<<16))
	if r != 0 {
		return nil, mf.HResult(r)
	}
	out.AddBuffer(buf)

	status, err := e.t.ProcessOutput(out)
	if err != nil {
		mf.Release(buf)
		if isNeedMoreInput(err) {
			return nil, nil // pipeline warm-up: try again next frame
		}
		return nil, fmt.Errorf("ProcessOutput: %w", err)
	}
	_ = status
	if e.staged&4 == 0 {
		e.staged |= 4
		log.Printf("[goencode] stage output: ok")
	}
	data, err := mf.SampleBytes(out)
	mf.Release(buf)
	if err != nil {
		return nil, err
	}
	if e.staged&8 == 0 {
		e.staged |= 8
		log.Printf("[goencode] stage bytes: ok (%d B)", len(data))
	}
	return []Packet{{
		Data:     data,
		Keyframe: annexBHasKeyframe(data),
		PTS:      f.PTS,
	}}, nil
}

// Close implements Encoder: drains the MFT, stops the pump and releases
// everything. Both COM references are released strictly after the pump
// goroutine has exited: they are two AddRefs of one object, and releasing
// under a live pump parked in IMFMediaEventGenerator::GetEvent is a
// use-after-free. When the pump did not exit, the references are
// deliberately leaked and the returned error wraps ErrLeaked; a recorded
// pump error is reported on the healthy path instead of a silent success.
func (e *softwareMFT) Close() error {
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
	if e.async {
		select {
		case <-e.drained:
		case <-time.After(drainTTL):
		}
	}
	if e.t != nil {
		e.t.ProcessMessage(mf.MFTMessageNotifyEndStreaming, 0)
	}

	if e.async {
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
			// Leak-not-crash: never release under a live pump.
			log.Printf("[goencode] Close: event pump did not exit (QueueEvent hr=0x%08x) - leaking MFT references instead of releasing under a live pump", qhr)
			e.mu.Lock()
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
	perr := e.pumpFailureLocked()
	e.mu.Unlock()
	if perr != nil {
		return fmt.Errorf("goencode: software encoder event pump failed: %w", perr)
	}
	return nil
}

// Backend implements Encoder.
func (e *softwareMFT) Backend() string { return e.backend }

// BackendInfo implements Informer: the software backend carries no adapter
// facts; the detail names the encoder MFT class.
func (e *softwareMFT) BackendInfo() BackendInfo {
	return BackendInfo{
		Backend: e.backend,
		Detail:  "Microsoft H.264 Encoder MFT (software, system-memory NV12)",
	}
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

func isNeedMoreInput(err error) bool {
	var h mf.HResult
	return errors.As(err, &h) && uint64(h) == mf.MFETransformNeedMoreInput
}

// annexBNalTypes scans Annex-B data for H.264 NAL unit types: sps (7),
// pps (8), idr (5). The byte after a start code (00 00 01) carries the
// type; payload bytes after it never count.
func annexBNalTypes(data []byte) (sps, pps, idr bool) {
	zeros := 0
	atType := false
	for _, b := range data {
		switch {
		case b == 0:
			zeros++
		case b == 1 && zeros >= 2:
			atType = true // type byte follows the start code
			zeros = 0
		default:
			if atType {
				switch b & 0x1F {
				case 5:
					idr = true
				case 7:
					sps = true
				case 8:
					pps = true
				}
				atType = false
			}
			zeros = 0
		}
	}
	return sps, pps, idr
}

// annexBHasKeyframe reports whether the data contains an IDR slice.
func annexBHasKeyframe(data []byte) bool {
	_, _, idr := annexBNalTypes(data)
	return idr
}
