//go:build windows && amd64

package openh264

import "unsafe"

// Struct layouts for windows/amd64, measured and verified against the
// v2.4.0 headers in bench/openh264-lab (MSVC natural alignment: pointers
// and int64 are 8-byte aligned). Pinned again by TestOpenH264StructLayout.

// SSourcePicture, codec_app_def.h:655-662. pData needs 8-byte alignment:
// 4 pad bytes after iStride; uiTimeStamp lands on 64, already 8-aligned;
// size 72.
type sourcePicture struct {
	iColorFormat int32             // off 0,  codec_app_def.h:656 (EVideoFormatType)
	iStride      [4]int32          // off 4,  codec_app_def.h:657
	_            [4]byte           // pad off 20 (alignof pointer = 8)
	pData        [4]unsafe.Pointer // off 24, codec_app_def.h:658
	iPicWidth    int32             // off 56, codec_app_def.h:659
	iPicHeight   int32             // off 60, codec_app_def.h:660
	uiTimeStamp  int64             // off 64, codec_app_def.h:661 (ms)
}

// SLayerBSInfo, codec_app_def.h:623-638. Size 40.
type layerBSInfo struct {
	uiTemporalId     uint8          // off 0,  codec_app_def.h:624
	uiSpatialId      uint8          // off 1,  codec_app_def.h:625
	uiQualityId      uint8          // off 2,  codec_app_def.h:626
	_                [1]byte        // pad off 3 (EVideoFrameType aligns 4)
	eFrameType       int32          // off 4,  codec_app_def.h:627
	uiLayerType      uint8          // off 8,  codec_app_def.h:628
	_                [3]byte        // pad off 9-11
	iSubSeqId        int32          // off 12, codec_app_def.h:634
	iNalCount        int32          // off 16, codec_app_def.h:635
	_                [4]byte        // pad off 20
	pNalLengthInByte unsafe.Pointer // off 24, codec_app_def.h:636 (int* per-NAL lengths)
	pBsBuf           unsafe.Pointer // off 32, codec_app_def.h:637
}

// SFrameBSInfo, codec_app_def.h:643-650. Size 5144.
type frameBSInfo struct {
	iLayerNum         int32                           // off 0,    codec_app_def.h:644
	_                 [4]byte                         // pad off 4 (layerBSInfo aligns 8)
	sLayerInfo        [maxLayerNumOfFrame]layerBSInfo // off 8, codec_app_def.h:645
	eFrameType        int32                           // off 5128, codec_app_def.h:647
	iFrameSizeInBytes int32                           // off 5132, codec_app_def.h:648
	uiTimeStamp       int64                           // off 5136, codec_app_def.h:649
}
