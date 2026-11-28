# goencode

**Version:** v0.1.0

Raw NV12 video frames → H.264 Annex-B byte stream via Windows Media
Foundation encoder MFTs. Pure Go syscalls — no cgo, no external binaries.
Windows-only; windows/386 and amd64 are first-class build targets.

Part of the screen-stream family: [godesktopdup](https://github.com/shinkar94/godesktopdup)
(DDA capture) → [goframeproc](https://github.com/shinkar94/goframeproc)
(frame processing, incl. `pkg/yuv` BGRA→NV12) → **goencode** (encoding) →
delivery (WebRTC / WebCodecs).

## Status (v0.1.0)

- **Validated end-to-end on healthy Windows machines (amd64)**: a full
  streaming run (screen capture → resize → NV12 → goencode → WebCodecs in
  the browser) held 30 FPS with the whole encode stage at ~1.4 ms per
  1080p frame (~4 Mbit/s output).
- **Machines with a broken Media Foundation encoder path** are detected on
  the first encode failure and degrade honestly: the backend status reports
  it instead of silently producing a broken stream.
- **windows/386 builds and tests are green** — the syscall layer is per-arch
  (Win32 stdcall passes 16-byte GUIDs by value, uint64 as two dwords) — but
  the encoder has **not yet been validated on real 386 hardware**; that run
  is pending (weak-tablet milestone).
- Roadmap: 386 tablet validation, hardware MFT + DXGI interop (v2),
  openh264 fallback via purego (v3) so machines without a working MFT get
  a codec we ship ourselves.

## API

```go
enc, err := goencode.NewEncoder(goencode.Options{
    Width: 640, Height: 400, Framerate: 15, LowLatency: true,
})
pk, err := enc.Encode(goencode.Frame{Data: nv12, Width: 640, Height: 400, Stride: 640, PTS: n})
// pk[0].Data — Annex-B NALs (SPS/PPS/IDR land in the first packet);
// enc.Backend() — truthful stats: "software" | "hardware" | ...
```

`Probe()` reports registered H.264 encoder MFT classes (`hardware`,
`software`, `hardware+software`, `none`) without constructing anything.
When `BitrateKbps <= 0` a ~0.07-bpp default is applied — the MFT has no
internal default and rejects output types without MF_MT_AVG_BITRATE.

## Notes

- The MFT is driven in dual mode: an async event pump when the MFT exposes
  IMFMediaEventGenerator, sync `ProcessOutput` polling otherwise.
- One machine quirk documented in the lab journal: some Windows installs
  accept the encoder (media types set, `ProcessInput` OK) but never produce
  output (`E_INVALIDARG`). goencode detects this within the first frames
  and surfaces it through the backend status instead of hanging.

## License

MIT
