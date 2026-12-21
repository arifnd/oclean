//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package oclean

import (
	"math"
	"testing"
)

func TestStatfsUint64(t *testing.T) {
	cases := []struct {
		name  string
		value any
		want  uint64
		ok    bool
	}{
		{name: "int32 positive", value: int32(4096), want: 4096, ok: true},
		{name: "int32 zero", value: int32(0), want: 0, ok: true},
		{name: "int32 negative", value: int32(-1), ok: false},
		{name: "int64 positive", value: int64(1 << 40), want: 1 << 40, ok: true},
		{name: "int64 zero", value: int64(0), want: 0, ok: true},
		{name: "int64 negative", value: int64(-1), ok: false},
		{name: "uint32", value: uint32(math.MaxUint32), want: math.MaxUint32, ok: true},
		{name: "uint64", value: uint64(math.MaxUint64), want: math.MaxUint64, ok: true},
		{name: "unsupported type", value: "4096", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := statfsUint64(tc.value)
			if ok != tc.ok || got != tc.want {
				t.Errorf("statfsUint64(%v) = (%d, %t), want (%d, %t)", tc.value, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestAvailableBytesFromBlocks(t *testing.T) {
	cases := []struct {
		name          string
		bsize, bavail uint64
		want          uint64
	}{
		{name: "normal", bsize: 4096, bavail: 100, want: 409600},
		{name: "zero block size", bsize: 0, bavail: 100, want: 0},
		{name: "zero available", bsize: 4096, bavail: 0, want: 0},
		{name: "below overflow limit", bsize: 2, bavail: math.MaxUint64 / 2, want: math.MaxUint64 - 1},
		{name: "overflow saturates", bsize: 2, bavail: math.MaxUint64/2 + 1, want: math.MaxUint64},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := availableBytesFromBlocks(tc.bsize, tc.bavail); got != tc.want {
				t.Errorf("availableBytesFromBlocks(%d, %d) = %d, want %d", tc.bsize, tc.bavail, got, tc.want)
			}
		})
	}
}
