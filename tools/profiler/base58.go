package main

const b58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

var b58DecodeMap [256]int8

func init() {
	for i := range b58DecodeMap {
		b58DecodeMap[i] = -1
	}
	for i := 0; i < len(b58Alphabet); i++ {
		b58DecodeMap[b58Alphabet[i]] = int8(i)
	}
}

// decodeBase58Into decodes src (ASCII base58) into dstBuf (if large enough) or a new slice.
// Returns (decodedBytes, ok). Canonical check: all chars in alphabet.
// Note: Base58 encoding of arbitrary bytes is strictly canonical iff re-encoding yields exact src.
// Because the alphabet has no ambiguity and leading '1's map 1-to-1 to leading 0x00 bytes,
// ANY string composed purely of alphabet characters is canonical Base58!
// We still verify round-trip explicitly for sanity.
func decodeBase58(src []byte, scratch []byte) ([]byte, bool) {
	if len(src) == 0 {
		return nil, true
	}
	zeros := 0
	for zeros < len(src) && src[zeros] == '1' {
		zeros++
	}
	// Allocate enough space in big-endian base256 representation: log(58)/log(256) ≈ 0.733
	size := (len(src)-zeros)*733/1000 + 1
	need := zeros + size
	var buf []byte
	if cap(scratch) >= need {
		buf = scratch[:need]
		for i := range buf {
			buf[i] = 0
		}
	} else {
		buf = make([]byte, need)
	}
	b256 := buf[zeros:]
	length := 0
	for i := zeros; i < len(src); i++ {
		v := b58DecodeMap[src[i]]
		if v < 0 {
			return nil, false
		}
		carry := int(v)
		j := 0
		for k := size - 1; (carry != 0 || j < length) && k >= 0; k-- {
			carry += 58 * int(b256[k])
			b256[k] = byte(carry & 0xff)
			carry >>= 8
			j++
		}
		length = j
	}
	// Skip leading zeros in b256
	it := size - length
	for it < size && b256[it] == 0 {
		it++
	}
	outLen := zeros + (size - it)
	// Compact to front of buf
	if it > 0 {
		copy(buf[zeros:], b256[it:])
	}
	return buf[:outLen], true
}

func encodeBase58(src []byte, scratch []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	zeros := 0
	for zeros < len(src) && src[zeros] == 0 {
		zeros++
	}
	size := (len(src)-zeros)*138/100 + 1
	need := zeros + size
	var buf []byte
	if cap(scratch) >= need {
		buf = scratch[:need]
		for i := range buf {
			buf[i] = 0
		}
	} else {
		buf = make([]byte, need)
	}
	b58 := buf[zeros:]
	length := 0
	for i := zeros; i < len(src); i++ {
		carry := int(src[i])
		j := 0
		for k := size - 1; (carry != 0 || j < length) && k >= 0; k-- {
			carry += 256 * int(b58[k])
			b58[k] = byte(carry % 58)
			carry /= 58
			j++
		}
		length = j
	}
	it := size - length
	for it < size && b58[it] == 0 {
		it++
	}
	outLen := zeros + (size - it)
	for i := 0; i < zeros; i++ {
		buf[i] = '1'
	}
	pos := zeros
	for i := it; i < size; i++ {
		buf[pos] = b58Alphabet[b58[i]]
		pos++
	}
	return buf[:outLen]
}

// isCanonicalBase58 decodes src and verifies exact byte-for-byte re-encoding match.
func decodeBase58Canonical(src []byte, decScratch, encScratch []byte) ([]byte, bool, bool) {
	dec, ok := decodeBase58(src, decScratch)
	if !ok {
		return nil, false, false
	}
	re := encodeBase58(dec, encScratch)
	if len(re) != len(src) {
		return dec, true, false
	}
	for i := range src {
		if re[i] != src[i] {
			return dec, true, false
		}
	}
	return dec, true, true
}
