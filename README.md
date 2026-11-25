# goencode

**Version:** v0.0.1 (skeleton)

Raw NV12 video frames → H.264 Annex-B byte stream via Windows Media
Foundation encoder MFTs. Pure Go syscalls — no cgo, no external binaries.

Part of the screen-stream family: [godesktopdup](https://github.com/shinkar94/godesktopdup)
(DDA capture) → [goframeproc](https://github.com/shinkar94/goframeproc)
(frame processing) → **goencode** (encoding) → WebRTC/RTP delivery.

## Status

v0 skeleton: the `Encoder` contract is frozen, the Media Foundation probe
(`MFTEnumEx`, hardware/software classes) is real and tested. Encoder
construction lands in v1 (software H.264 MFT), then v2 hardware MFT +
DXGI interop (zero-copy from a D3D11 texture), then an openh264 fallback
via purego.

## API sketch

```go
enc, err := goencode.NewEncoder(goencode.Options{
    Width: 640, Height: 400, Framerate: 15, LowLatency: true,
})
pk, err := enc.Encode(goencode.Frame{Data: nv12, Width: 640, Height: 400, Stride: 640, PTS: n})
// pk[0].Data — Annex-B NALs; enc.Backend() — "hardware" | "software" (truthful stats)
```

`Probe()` reports registered H.264 encoder MFT classes (`hardware`,
`software`, `hardware+software`, `none`) without constructing anything.

## License

MIT
