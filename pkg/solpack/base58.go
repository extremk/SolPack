package solpack

import (
	"encoding/binary"
	"math/bits"
)

const (
	b58Alphabet    = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	base58_5       = uint64(656356768)          // 58^5 < 2^30
	base58_10      = uint64(430804206899405824) // 58^10 < 2^59
	base58_10Shift = 5                          // bits.LeadingZeros64(58^10) == 5
	base58_10Norm  = base58_10 << base58_10Shift
)

var (
	b58PairTable [3364][2]byte
	base58_10Inv uint64
	pow58Table   = [11]uint64{
		1,
		58,
		3364,
		195112,
		11316496,
		656356768,
		38068692544,
		2207984167552,
		128063081718016,
		7427658739644928,
		430804206899405824,
	}
)

func init() {
	for i := 0; i < 3364; i++ {
		b58PairTable[i] = [2]byte{b58Alphabet[i/58], b58Alphabet[i%58]}
	}
	base58_10Inv, _ = bits.Div64(^base58_10Norm, ^uint64(0), base58_10Norm)
}

// Compile-time Base58 decode lookup table so DecodeBase58* is safe to call from any init().
var b58DecodeMap = [256]int8{
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, 0, 1, 2, 3, 4, 5, 6, 7, 8, -1, -1, -1, -1, -1, -1,
	-1, 9, 10, 11, 12, 13, 14, 15, 16, -1, 17, 18, 19, 20, 21, -1,
	22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, -1, -1, -1, -1, -1,
	-1, 33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, -1, 44, 45, 46,
	47, 48, 49, 50, 51, 52, 53, 54, 55, 56, 57, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
	-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
}

// divMod58_10 computes (q, r) = (hi*2^64 + lo) / 58^10 for any hi < 58^10
// using Moller-Granlund 2-by-1 invariant multiplication (zero hardware DIV instructions).
func divMod58_10(hi, lo uint64) (uint64, uint64) {
	u1 := (hi << base58_10Shift) | (lo >> (64 - base58_10Shift))
	u0 := lo << base58_10Shift
	q1, q0 := bits.Mul64(base58_10Inv, u1)
	q0, c := bits.Add64(q0, u0, 0)
	q1, _ = bits.Add64(q1, u1, c)
	q1++
	r := u0 - q1*base58_10Norm
	if r > q0 {
		q1--
		r += base58_10Norm
	}
	if r >= base58_10Norm {
		q1++
		r -= base58_10Norm
	}
	return q1, r >> base58_10Shift
}

// emit58_5 writes exactly 5 base-58 digits for v < 58^5 into dst[0:5].
func emit58_5(dst []byte, v uint32) {
	q1 := v / 3364
	p0 := v - q1*3364
	q2 := q1 / 3364
	p1 := q1 - q2*3364
	dst[0] = b58Alphabet[q2]
	pair1 := b58PairTable[p1]
	dst[1] = pair1[0]
	dst[2] = pair1[1]
	pair0 := b58PairTable[p0]
	dst[3] = pair0[0]
	dst[4] = pair0[1]
}

// DecodeBase5832 decodes a canonical 32-byte Base58 string (Solana pubkey / blockhash).
// Uses 4 unrolled uint64 limbs in 10-digit chunks (58^10 < 2^59) for ~2.5x speedup.
func DecodeBase5832(src []byte) ([32]byte, bool) {
	var out [32]byte
	n := len(src)
	if n < 32 || n > 44 {
		return out, false
	}
	zeros := 0
	for zeros < n && src[zeros] == '1' {
		zeros++
	}
	if zeros == n {
		return out, zeros == 32
	}
	if zeros >= 32 {
		return out, false
	}

	var l0, l1, l2, l3 uint64
	i := zeros
	for i < n {
		end := i + 10
		if end > n {
			end = n
		}
		cnt := end - i
		var chunk uint64
		for ; i < end; i++ {
			v := b58DecodeMap[src[i]]
			if v < 0 {
				return out, false
			}
			chunk = chunk*58 + uint64(v)
		}
		mult := pow58Table[cnt]
		hi, lo := bits.Mul64(l3, mult)
		lo, c := bits.Add64(lo, chunk, 0)
		l3 = lo
		carry := hi + c

		hi, lo = bits.Mul64(l2, mult)
		lo, c = bits.Add64(lo, carry, 0)
		l2 = lo
		carry = hi + c

		hi, lo = bits.Mul64(l1, mult)
		lo, c = bits.Add64(lo, carry, 0)
		l1 = lo
		carry = hi + c

		hi, lo = bits.Mul64(l0, mult)
		lo, c = bits.Add64(lo, carry, 0)
		l0 = lo
		if hi+c != 0 {
			return out, false
		}
	}

	binary.BigEndian.PutUint64(out[0:8], l0)
	binary.BigEndian.PutUint64(out[8:16], l1)
	binary.BigEndian.PutUint64(out[16:24], l2)
	binary.BigEndian.PutUint64(out[24:32], l3)

	actualZeros := 0
	for actualZeros < 32 && out[actualZeros] == 0 {
		actualZeros++
	}
	if actualZeros != zeros {
		return out, false
	}
	return out, true
}

// DecodeBase5864 decodes a canonical 64-byte Base58 string (Solana Ed25519 signature).
// Uses 8 uint64 limbs in 10-digit chunks (58^10 < 2^59).
func DecodeBase5864(src []byte) ([64]byte, bool) {
	var out [64]byte
	n := len(src)
	if n < 64 || n > 88 {
		return out, false
	}
	zeros := 0
	for zeros < n && src[zeros] == '1' {
		zeros++
	}
	if zeros == n {
		return out, zeros == 64
	}
	if zeros >= 64 {
		return out, false
	}

	var limbs [8]uint64
	i := zeros
	for i < n {
		end := i + 10
		if end > n {
			end = n
		}
		cnt := end - i
		var chunk uint64
		for ; i < end; i++ {
			v := b58DecodeMap[src[i]]
			if v < 0 {
				return out, false
			}
			chunk = chunk*58 + uint64(v)
		}
		mult := pow58Table[cnt]
		carry := chunk
		for j := 7; j >= 0; j-- {
			hi, lo := bits.Mul64(limbs[j], mult)
			lo2, c := bits.Add64(lo, carry, 0)
			limbs[j] = lo2
			carry = hi + c
		}
		if carry != 0 {
			return out, false
		}
	}

	for j := 0; j < 8; j++ {
		binary.BigEndian.PutUint64(out[j*8:(j+1)*8], limbs[j])
	}

	actualZeros := 0
	for actualZeros < 64 && out[actualZeros] == 0 {
		actualZeros++
	}
	if actualZeros != zeros {
		return out, false
	}
	return out, true
}

// DecodeBase58 decodes an arbitrary-length Base58 byte slice into scratch (if large enough)
// or a newly allocated slice. Empty input returns (nil, true).
// Uses uint64 big-endian limbs in 10-digit chunks (58^10 < 2^59).
func DecodeBase58(src []byte, scratch []byte) ([]byte, bool) {
	n := len(src)
	if n == 0 {
		return nil, true
	}
	zeros := 0
	for zeros < n && src[zeros] == '1' {
		zeros++
	}
	if zeros == n {
		if cap(scratch) >= zeros {
			out := scratch[:zeros]
			clear(out)
			return out, true
		}
		return make([]byte, zeros), true
	}

	remDigits := n - zeros
	if remDigits <= 10 {
		// Fast single-uint64 path (covers ComputeBudget 5B/9B and short payloads).
		var v uint64
		for i := zeros; i < n; i++ {
			d := b58DecodeMap[src[i]]
			if d < 0 {
				return nil, false
			}
			v = v*58 + uint64(d)
		}
		var tmp [8]byte
		binary.BigEndian.PutUint64(tmp[:], v)
		skip := bits.LeadingZeros64(v) >> 3
		dataBytes := 8 - skip
		total := zeros + dataBytes
		var out []byte
		if cap(scratch) >= total {
			out = scratch[:total]
		} else {
			out = make([]byte, total)
		}
		clear(out[:zeros])
		copy(out[zeros:], tmp[skip:])
		return out, true
	}

	maxBytes := remDigits*733/1000 + 8
	nLimbs := (maxBytes + 7) / 8
	var stackLimbs [160]uint64
	var limbs []uint64
	if nLimbs <= len(stackLimbs) {
		limbs = stackLimbs[:nLimbs]
	} else {
		limbs = make([]uint64, nLimbs)
	}

	used := 0
	i := zeros
	for i < n {
		end := i + 10
		if end > n {
			end = n
		}
		cnt := end - i
		var chunk uint64
		for ; i < end; i++ {
			v := b58DecodeMap[src[i]]
			if v < 0 {
				return nil, false
			}
			chunk = chunk*58 + uint64(v)
		}
		mult := pow58Table[cnt]
		carry := chunk
		k := 0
		for j := nLimbs - 1; (carry != 0 || k < used) && j >= 0; j-- {
			hi, lo := bits.Mul64(limbs[j], mult)
			lo2, c := bits.Add64(lo, carry, 0)
			limbs[j] = lo2
			carry = hi + c
			k++
		}
		used = k
	}

	firstLimb := nLimbs - used
	for firstLimb < nLimbs && limbs[firstLimb] == 0 {
		firstLimb++
	}
	if firstLimb == nLimbs {
		if cap(scratch) >= zeros {
			out := scratch[:zeros]
			clear(out)
			return out, true
		}
		return make([]byte, zeros), true
	}

	firstVal := limbs[firstLimb]
	skipBytes := bits.LeadingZeros64(firstVal) >> 3
	dataBytes := (nLimbs-firstLimb)*8 - skipBytes
	total := zeros + dataBytes

	var out []byte
	if cap(scratch) >= total {
		out = scratch[:total]
	} else {
		out = make([]byte, total)
	}
	clear(out[:zeros])
	var firstBuf [8]byte
	binary.BigEndian.PutUint64(firstBuf[:], firstVal)
	pos := zeros + copy(out[zeros:], firstBuf[skipBytes:])
	for j := firstLimb + 1; j < nLimbs; j++ {
		binary.BigEndian.PutUint64(out[pos:pos+8], limbs[j])
		pos += 8
	}
	return out, true
}

// AppendEncodeBase58 appends the canonical Base58 encoding of src to dst.
// Uses division-free Moller-Granlund 2-by-1 base-58^10 reduction and 58^2 LUT pairs
// (zero hardware 128-by-64 DIV instructions) with fast paths for <= 8B payloads.
func AppendEncodeBase58(dst []byte, src []byte) []byte {
	n := len(src)
	if n == 0 {
		return dst
	}
	zeros := 0
	for zeros < n && src[zeros] == 0 {
		zeros++
	}
	for z := 0; z < zeros; z++ {
		dst = append(dst, '1')
	}
	if zeros == n {
		return dst
	}

	rem := src[zeros:]
	if len(rem) <= 8 {
		var v uint64
		for _, b := range rem {
			v = (v << 8) | uint64(b)
		}
		var tmp [12]byte
		outPos := len(tmp)
		if v >= base58_10 {
			q := v / base58_10
			r := v - q*base58_10
			hi5 := uint32(r / base58_5)
			lo5 := uint32(r - uint64(hi5)*base58_5)
			outPos -= 10
			emit58_5(tmp[outPos:outPos+5], hi5)
			emit58_5(tmp[outPos+5:outPos+10], lo5)
			v = q
		}
		for v >= 3364 {
			q := v / 3364
			p := v - q*3364
			v = q
			outPos -= 2
			pair := b58PairTable[p]
			tmp[outPos] = pair[0]
			tmp[outPos+1] = pair[1]
		}
		if v >= 58 {
			outPos -= 2
			pair := b58PairTable[v]
			tmp[outPos] = pair[0]
			tmp[outPos+1] = pair[1]
		} else if v > 0 {
			outPos--
			tmp[outPos] = b58Alphabet[v]
		}
		return append(dst, tmp[outPos:]...)
	}

	nLimbs := (len(rem) + 7) / 8
	var stackLimbs [160]uint64
	var limbs []uint64
	if nLimbs <= len(stackLimbs) {
		limbs = stackLimbs[:nLimbs]
	} else {
		limbs = make([]uint64, nLimbs)
	}
	pad := nLimbs*8 - len(rem)
	idx := 0
	if pad == 0 {
		limbs[0] = binary.BigEndian.Uint64(rem[:8])
		idx = 8
	} else {
		var first uint64
		for i := 0; i < 8-pad; i++ {
			first = (first << 8) | uint64(rem[idx])
			idx++
		}
		limbs[0] = first
	}
	for j := 1; j < nLimbs; j++ {
		limbs[j] = binary.BigEndian.Uint64(rem[idx : idx+8])
		idx += 8
	}

	maxOut := len(rem)*138/100 + 16
	var stackOut [2048]byte
	var tmp []byte
	if maxOut <= len(stackOut) {
		tmp = stackOut[:maxOut]
	} else {
		tmp = make([]byte, maxOut)
	}
	outPos := len(tmp)

	start := 0
	for start < nLimbs {
		var r uint64
		for j := start; j < nLimbs; j++ {
			var q uint64
			q, r = divMod58_10(r, limbs[j])
			limbs[j] = q
		}
		for start < nLimbs && limbs[start] == 0 {
			start++
		}
		if start < nLimbs {
			hi5 := uint32(r / base58_5)
			lo5 := uint32(r - uint64(hi5)*base58_5)
			outPos -= 10
			emit58_5(tmp[outPos:outPos+5], hi5)
			emit58_5(tmp[outPos+5:outPos+10], lo5)
		} else {
			if r >= base58_5 {
				hi5 := uint32(r / base58_5)
				lo5 := uint32(r - uint64(hi5)*base58_5)
				outPos -= 5
				emit58_5(tmp[outPos:outPos+5], lo5)
				r = uint64(hi5)
			}
			v := uint32(r)
			for v >= 3364 {
				q := v / 3364
				p := v - q*3364
				v = q
				outPos -= 2
				pair := b58PairTable[p]
				tmp[outPos] = pair[0]
				tmp[outPos+1] = pair[1]
			}
			if v >= 58 {
				outPos -= 2
				pair := b58PairTable[v]
				tmp[outPos] = pair[0]
				tmp[outPos+1] = pair[1]
			} else if v > 0 {
				outPos--
				tmp[outPos] = b58Alphabet[v]
			}
		}
	}
	return append(dst, tmp[outPos:]...)
}

// EncodeBase58String returns the canonical Base58 string for src.
func EncodeBase58String(src []byte) string {
	var buf [96]byte
	return string(AppendEncodeBase58(buf[:0], src))
}
