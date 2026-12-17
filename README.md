# goencode

**Version:** v0.4.0

Raw NV12 video frames → H.264 Annex-B byte stream via Windows Media
Foundation encoder MFTs. Pure Go syscalls — no cgo, no external binaries.
Windows-only; windows/386 and amd64 are first-class build targets.

Part of the screen-stream family: [godesktopdup](https://github.com/shinkar94/godesktopdup)
(DDA capture) → [goframeproc](https://github.com/shinkar94/goframeproc)
(frame processing, incl. `pkg/yuv` BGRA→NV12) → **goencode** (encoding) →
delivery (WebRTC / WebCodecs).

## Status (validated through v0.3.3)

- **Validated end-to-end on healthy Windows machines (amd64)**: a full
  streaming run (screen capture → resize → NV12 → goencode → WebCodecs in
  the browser) held 30 FPS with the whole encode stage at ~1.4 ms per
  1080p frame (~4 Mbit/s output).
- **Validated on real windows/386 hardware** (Atom Z3735F tablet,
  Windows 10 1803 x86): the isolated encoder test (320×240) passed three
  runs in a row (SPS/keyframe/Annex-B verified), and the full streaming
  bench — capture → NV12 → goencode → H264 — completed all scenarios
  with zero crashes, `encoderBackend=software`.
- **Machines with a broken Media Foundation encoder path** are detected on
  the first encode failure and degrade honestly: the backend status reports
  it instead of silently producing a broken stream.
- Roadmap: DXGI zero-copy hardware path (v0.5.0, feeds GPU textures to the
  hardware encoder); non-Windows platforms remain out of scope.

## 32-bit note (windows/386)

Some 32-bit mfplat implementations read hidden stack slots beyond their
declared COM signatures and write through them when non-null (found on
real hardware: an undocumented fourth slot in `IMFMediaBuffer::Lock`).
goencode pads every MFT vtable call with zero slots on 386, which makes
those hidden reads harmless. amd64 needs no padding and uses the
documented calling convention.

## API

```go
enc, err := goencode.NewEncoder(goencode.Options{
    Width: 640, Height: 400, Framerate: 15, LowLatency: true,
})
pk, err := enc.Encode(goencode.Frame{Data: nv12, Width: 640, Height: 400, Stride: 640, PTS: n})
// pk[0].Data — Annex-B NALs (SPS/PPS/IDR land in the first packet);
// enc.Backend() — truthful stats: "software" | "hardware"
if inf, ok := enc.(goencode.Informer); ok {
    bi := inf.BackendInfo() // backend, vendor, adapter LUID, detail
}
```

`Probe()` reports registered H.264 encoder MFT classes (`hardware`,
`software`, `hardware+software`, `none`) without constructing anything.
When `BitrateKbps <= 0` a ~0.07-bpp default is applied — the MFT has no
internal default and rejects output types without MF_MT_AVG_BITRATE.

### Backends (v0.4.0)

`Options.Backend` selects the encode backend; `""` and `"software"` (the
default) build the software Microsoft H.264 encoder MFT exactly as before:

- `"auto"` — probe-gated hardware attempt with unconditional software
  fallback: the hardware encoder MFT is enumerated (Store codec extensions
  skipped by name — their activation fail-fasts natively), the D3D device
  is created on the adapter matching the MFT's vendor BEFORE any other
  attach (a wrong-adapter probe poisons the Intel QSV runtime per-process),
  the SET_D3D_MANAGER handshake plus both media types are proven with a
  throwaway transform, and a failed attempt is cached per process.
  `Options.PreferHardware` is the alias of `"auto"` when `Backend` is
  empty (its long-documented behavior).
- `"hardware"` — hardware only: an unprovable hardware path returns
  `HardwareUnavailableError` (probe snapshot + per-candidate failures)
  instead of silently falling back.
- Unknown values fail the constructor. windows/386 has no hardware path:
  `"auto"` behaves as software with one log line, `"hardware"` returns the
  honest error.

The hardware backend (amd64 only) feeds per-frame system-memory NV12
copies through the async event pump: one fresh buffer per frame, our
reference released at the next NeedInput, drain + `NOTIFY_END_STREAMING`
before anything is released at Close.

## Notes

- The MFT is driven in dual mode: an async event pump when the MFT exposes
  IMFMediaEventGenerator, sync `ProcessOutput` polling otherwise. The
  hardware backend is always async (hardware MFTs are enumerated with
  MFT_ENUM_FLAG_HARDWARE|ASYNCMFT).
- `Options.LowLatency` wires `CODECAPI_AVLowLatencyMode` on the encoder
  MFT (ICodecAPI, both backends): the MFT pipeline queue is bypassed and
  frames are emitted as soon as they are encoded. MFTs without ICodecAPI
  keep the default buffered behavior.
- One machine quirk documented in the lab journal: some Windows installs
  accept the encoder (media types set, `ProcessInput` OK) but never produce
  output (`E_INVALIDARG`). goencode detects this within the first frames
  and surfaces it through the backend status instead of hanging.

## License

MIT
