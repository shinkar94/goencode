//go:build windows && (386 || amd64)

package goencode

import "testing"

func TestAnnexBNalTypes(t *testing.T) {
	cases := []struct {
		name          string
		data          []byte
		sps, pps, idr bool
	}{
		{"empty", nil, false, false, false},
		{"idr 4-byte start code", []byte{0, 0, 0, 1, 0x65, 1, 2, 3}, false, false, true},
		{"sps 3-byte start code", []byte{0, 0, 1, 0x67, 9, 9}, true, false, false},
		{"pps", []byte{0, 0, 0, 1, 0x68}, false, true, false},
		{
			"first mft sample: sps+pps+idr",
			[]byte{0, 0, 0, 1, 0x67, 0x64, 0x00, 0x1F, 0, 0, 0, 1, 0x68, 0xEC, 0xB3, 0, 0, 0, 1, 0x65, 0x88, 0x84},
			true, true, true,
		},
		{"non-idr slice", []byte{0, 0, 0, 1, 0x41, 9}, false, false, false},
		{"long zero run", []byte{0, 0, 0, 0, 0, 1, 0x67}, true, false, false},
		{"type byte inside payload", []byte{0, 0, 0, 1, 0x65, 0x67, 0x68}, false, false, true},
		{"zeros without 01 is not a start code", []byte{5, 6, 0, 0, 0x67}, false, false, false},
		{"trailing start code without type byte", []byte{0, 0, 0, 1, 0x41, 0, 0}, false, false, false},
	}
	for _, c := range cases {
		sps, pps, idr := annexBNalTypes(c.data)
		if sps != c.sps || pps != c.pps || idr != c.idr {
			t.Errorf("%s: got sps=%v pps=%v idr=%v, want %v/%v/%v",
				c.name, sps, pps, idr, c.sps, c.pps, c.idr)
		}
	}
}
