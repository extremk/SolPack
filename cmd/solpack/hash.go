package main

import (
	"encoding/hex"
	"io"
	"os"
	"sync"

	"github.com/klauspost/cpuid/v2"
	"github.com/zeebo/xxh3"
)

const (
	// verifyHashAlgo identifies the 128-bit xxHash algorithm (XXH3-128) used for
	// byte-exact JSON roundtrip verification across solpack CLI paths.
	verifyHashAlgo  = "xxh3-128"
	hashFileBufSize = 4 << 20 // 4 MiB reusable read buffer for full-speed file hashing
)

// xxhashSIMDModeFor maps detected CPU features to the exact runtime SIMD dispatch
// path selected by github.com/zeebo/xxh3.
func xxhashSIMDModeFor(has func(cpuid.FeatureID) bool) string {
	switch {
	case has(cpuid.AVX512F):
		return "AVX-512+AVX2"
	case has(cpuid.AVX2):
		return "AVX2"
	case has(cpuid.SSE2):
		return "SSE2"
	case has(cpuid.ASIMD):
		return "NEON"
	default:
		return "scalar"
	}
}

// xxhashSIMDMode returns the active xxHash (zeebo/xxh3) SIMD acceleration mode
// on the current CPU.
func xxhashSIMDMode() string {
	return xxhashSIMDModeFor(func(f cpuid.FeatureID) bool {
		return cpuid.CPU.Has(f)
	})
}

// xxhashLabel formats the verify hash algorithm with its active runtime SIMD mode.
func xxhashLabel() string {
	return verifyHashAlgo + " (" + xxhashSIMDMode() + ")"
}

var hashFileBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, hashFileBufSize)
		return &b
	},
}

// newVerifyHasher returns a streaming XXH3-128 hasher (AVX-512/AVX2/SSE2/NEON accelerated).
func newVerifyHasher() *xxh3.Hasher128 {
	return xxh3.New128()
}

// formatXXH3 encodes a 128-bit XXH3 digest into a 32-character lowercase hex string.
func formatXXH3(u xxh3.Uint128) string {
	b := u.Bytes()
	return hex.EncodeToString(b[:])
}

// hashBytesXXH3 computes the 16-byte XXH3-128 digest of data.
func hashBytesXXH3(data []byte) [16]byte {
	return xxh3.Hash128(data).Bytes()
}

// hashFile streams path using a pooled 4 MiB buffer and returns its 32-char
// lowercase XXH3-128 hex digest alongside the exact byte count read.
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	bp := hashFileBufPool.Get().(*[]byte)
	buf := *bp
	defer hashFileBufPool.Put(bp)

	h := newVerifyHasher()
	var total int64
	for {
		n, err := f.Read(buf)
		if n > 0 {
			total += int64(n)
			_, _ = h.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", 0, err
		}
	}
	return formatXXH3(h.Sum128()), total, nil
}
