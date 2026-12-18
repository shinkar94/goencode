# goencode

**Version:** v0.5.0 (draft — working tree, unreleased)

Raw NV12 video frames → H.264 Annex-B byte stream via Windows Media
Foundation encoder MFTs — plus the GPU zero-copy path: resident BGRA
textures converted on the GPU (VideoProcessor) straight into a
D3D-bound hardware encoder. Pure Go syscalls — no cgo, no external
binaries. Windows-only; windows/386 and amd64 are first-class build
targets (the hardware/GPU paths are amd64-only).

Part of the screen-stream family: [godesktopdup](https://github.com/shinkar94/godesktopdup)
(DDA capture) → [goframeproc](https://github.com/shinkar94/goframeproc)
(frame processing, incl. `pkg/yuv` BGRA→NV12) → **goencode** (encoding) →
delivery (WebRTC / WebCodecs).

## Status (validated through v0.5.0 draft)

- **Validated end-to-end on healthy Windows machines (amd64)**: a full
  streaming run (screen capture → resize → NV12 → goencode → WebCodecs in
  the browser) held 30 FPS with the whole encode stage at ~1.4 ms per
  1080p frame (~4 Mbit/s output).
- **Validated on real windows/386 hardware** (Atom Z3735F tablet,
  Windows 10 1803 x86): the isolated encoder test (320×240) passed three
  runs in a row (SPS/keyframe/Annex-B verified), and the full streaming
  bench — capture → NV12 → goencode → H264 — completed all scenarios
  with zero crashes, `encoderBackend=software`.
- **GPU zero-copy path (v0.5.0)** validated on the i7 hybrid bench:
  `NewGPUEncoder` binds the NVIDIA MFT to an NVIDIA caller device and QSV
  to an Intel caller device (true zero-copy, vendor-matched, 10-frame
  Annex-B runs with SPS+PPS+IDR on both), and the VideoProcessor BT.601
  studio conversion passes the PSNR gate against the CPU kernel
  (58.9-60.6 dB on synthetic content in the restricted test session; the
  lab's desktop-row evidence is 99.00 byte-exact).
- **Machines with a broken Media Foundation encoder path** are detected on
  the first encode failure and degrade honestly: the backend status reports
  it instead of silently producing a broken stream.
- Roadmap: HDR/BT.2020 color-space branch behind the `Options.ColorSpace`
  seam (Phase B+); non-Windows platforms remain out of scope.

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

### GPU zero-copy path (v0.5.0, windows/amd64)

`NewGPUEncoder(opts, device)` builds a hardware encoder bound to the
CALLER's D3D11 device — pass the capture device as an opaque pointer
(goencode never imports capture packages and never releases the device).
The hardware encoder MFT is chosen by vendor match with the device's
adapter (NVIDIA capture device → NVIDIA MFT = true zero-copy; Intel →
QSV); no match returns `HardwareUnavailableError` — fall back to
`NewEncoder` with the system-memory hardware path or software. The
constructor validates first: a nil device, odd/zero dimensions and an
unknown `Options.ColorSpace` fail before any hardware work; on windows/386
the honest `HardwareUnavailableError` answer stays (software path only).

```go
enc, err := goencode.NewGPUEncoder(opts, captureDevicePointer /* ID3D11Device* */)
pk, err := enc.EncodeTexture(goencode.TextureFrame{
    Tex: tex /* ID3D11Texture2D* BGRA8 */, Width: 2560, Height: 1440, PTS: n,
})
```

Ownership contract (decision В4 release-after-submit, lab-proven on both
vendors): every frame converts into a FRESH NV12 texture on the GPU —
nothing the MFT has seen is ever rewritten; the encoder drops its own
references right after `ProcessInput` returns (the MFT holds its chain,
D3D11 defers destruction until queued GPU work completes), so nothing is
held to Close. `Tex` is read-only for the encoder; the caller may release
it right after `EncodeTexture` returns. Frames carry NO cursor (decision
В3 — overlay belongs to the client).

Input texture requirements (the VP input contract): BGRA8
(`DXGI_FORMAT_B8G8R8A8_UNORM`), default usage, created with
`D3D11_BIND_SHADER_RESOURCE | D3D11_BIND_RENDER_TARGET` — some drivers
reject VP input views without RENDER_TARGET. Any even source size works;
the VideoProcessor scales to the encoder's configured size.

Color-space seam (decision В5): `Options.ColorSpace` parameterizes the
VideoProcessor setup; the zero value `ColorSpaceBT601Studio` is the proven
default (BT.601 matrix, studio 16..235 range — byte-parity with the CPU
conversion path). Unknown values fail the constructor; the HDR/BT.2020
branch is a planned Phase B+ hook, not a silent substitution.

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
