# goencode

**Version:** v0.2.0

Raw NV12 video frames → H.264 Annex-B byte stream on Windows: the
Microsoft software encoder MFT (Media Foundation) first, with a bundled
Cisco openh264 DLL as an automatic fallback. Pure Go syscalls — no cgo,
no external binaries. Windows-only; windows/386 and amd64 are first-class
build targets.

Part of the screen-stream family: [godesktopdup](https://github.com/shinkar94/godesktopdup)
(DDA capture) → [goframeproc](https://github.com/shinkar94/goframeproc)
(frame processing, incl. `pkg/yuv` BGRA→NV12) → **goencode** (encoding) →
delivery (WebRTC / WebCodecs).

## Status (v0.2.0)

- **Validated end-to-end on healthy Windows machines (amd64)**: a full
  streaming run (screen capture → resize → NV12 → goencode → WebCodecs in
  the browser) held 30 FPS with the whole encode stage at ~1.4 ms per
  1080p frame (~4 Mbit/s output).
- **Validated on real windows/386 hardware** (Atom Z3735F tablet,
  Windows 10 1803 x86): the isolated encoder test (320×240) passed three
  runs in a row (SPS/keyframe/Annex-B verified), and the full streaming
  bench — capture → NV12 → goencode → H264 — completed all scenarios
  with zero crashes, `encoderBackend=software`.
- **Machines with a broken Media Foundation encoder path** are detected
  on the first encode failure and degrade honestly: the backend status
  reports it instead of silently producing a broken stream. With v0.2.0
  the auto policy additionally falls back to the bundled openh264
  backend, so such machines now get a working stream.
- Roadmap: hardware MFT + DXGI interop (v2); non-Windows platforms remain
  out of scope.

## Backends

`NewEncoder` picks a backend by `Options.PreferBackend`:

| value | behavior |
|---|---|
| `""` / `"auto"` | software MFT first (trial-encoded with 5 synthetic frames, 2s budget); on absence, construct failure or trial failure → bundled openh264 |
| `"mft"` | software MFT only; failures return `ErrNoEncoder` |
| `"openh264"` | bundled openh264 only |

`Backend()` reports what actually runs: `"software"` (Media Foundation
MFT), `"openh264"` (Cisco DLL), `"hardware"` (future) or `"none"`.

- A failed MFT trial logs one line:
  `[goencode] MFT unusable (<err>) — falling back to openh264`. The
  verdict is cached per process — later constructors skip the MFT.
- The openh264 path ships `openh264-2.4.0-win{32,64}.dll` (embedded per
  architecture), extracted on first use to
  `%LOCALAPPDATA%\goencode\openh264\` (`os.TempDir()` fallback), file
  name suffixed with the pinned SHA256 prefix; the extracted file and
  every fresh write are re-hashed against the pinned constant and the
  DLL is loaded by absolute path only. Provenance and hashes:
  `internal/openh264/assets/PROVENANCE.md`.
- The openh264 path converts NV12→I420 with a zero-alloc scalar kernel
  and emits Annex-B directly (4-byte start codes; IDR on frame 0, then
  every `GopSeconds`×fps frames, default 30).
- `Options.LowLatency` is not wired into the MFT driver yet (no
  `CODECAPI_AVLowLatencyMode` call) — known v0.2.x TODO; the openh264
  backend needs no flag (no B-frames in its configuration).

## 32-bit note (windows/386)

Some 32-bit mfplat implementations read hidden stack slots beyond their
declared COM signatures and write through them when non-null (found on
real hardware: an undocumented fourth slot in `IMFMediaBuffer::Lock`).
goencode pads every MFT vtable call with zero slots on 386, which makes
those hidden reads harmless. amd64 needs no padding and uses the
documented calling convention. The openh264 binding is not COM and not
affected; its 386 struct layouts are pinned by tests that execute the
win32 DLL under WOW64.

## API

```go
enc, err := goencode.NewEncoder(goencode.Options{
    Width: 640, Height: 400, Framerate: 15, LowLatency: true,
})
pk, err := enc.Encode(goencode.Frame{Data: nv12, Width: 640, Height: 400, Stride: 640, PTS: n})
// pk[0].Data — Annex-B NALs (SPS/PPS/IDR land in the first packet);
// enc.Backend() — truthful stats: "software" | "openh264" | ...
```

`Probe()` reports registered H.264 encoder MFT classes (`hardware`,
`software`, `hardware+software`, `none`) without constructing anything.
When `BitrateKbps <= 0` a ~0.07-bpp default is applied on both backends
— the MFT has no internal default and rejects output types without
MF_MT_AVG_BITRATE; the openh264 path mirrors it.

## Notes

- The MFT is driven in dual mode: an async event pump when the MFT
  exposes IMFMediaEventGenerator, sync `ProcessOutput` polling otherwise.
- One machine quirk documented in the lab journal: some Windows installs
  accept the encoder (media types set, `ProcessInput` OK) but never
  produce output (`E_INVALIDARG`). goencode detects this within the first
  frames — auto policy falls back to openh264; forced `"mft"` surfaces it
  through the backend status instead of hanging.

## License

MIT. The bundled openh264 binaries carry Cisco's binary license (BSD
2-clause + AVC/H.264 patent portfolio terms) — see
`internal/openh264/assets/LICENSE.openh264-binary.txt`; integrators must
display "OpenH264 Video Codec provided by Cisco Systems, Inc." where
licensing information is presented.
