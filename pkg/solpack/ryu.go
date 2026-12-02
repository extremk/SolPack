package solpack

import (
	"math"
	"strconv"
)

// pow10Table caches exact float64 powers of 10 for decimals 0..22 (fast path).
var pow10Table = [23]float64{
	1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9,
	1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19,
	1e20, 1e21, 1e22,
}

func pow10F64(dec uint8) float64 {
	if int(dec) < len(pow10Table) {
		return pow10Table[dec]
	}
	return math.Pow10(int(dec))
}

// AppendRyuF64 appends a finite float64 formatted identically to Rust's
// ryu::Buffer::format_finite / serde_json f64 formatting:
//   - 0 -> "0.0" (or "-0.0" if sign bit set)
//   - whole numbers with kk <= 16 -> trailing ".0"
//   - fractional numbers with -5 < kk <= 0 -> "0.00...digits" (threshold 1e-5)
//   - scientific notation -> lowercase 'e', no '+' sign, no leading zeros in exponent
func AppendRyuF64(dst []byte, f float64) []byte {
	if f == 0 {
		if math.Signbit(f) {
			return append(dst, "-0.0"...)
		}
		return append(dst, "0.0"...)
	}
	if f < 0 {
		dst = append(dst, '-')
		f = -f
	}
	// Go's strconv.AppendFloat('e', -1, 64) uses Ryū shortest round-trip decimal digits.
	var tmp [32]byte
	s := strconv.AppendFloat(tmp[:0], f, 'e', -1, 64)
	eIdx := 0
	for eIdx < len(s) && s[eIdx] != 'e' {
		eIdx++
	}
	// Parse exponent
	expNeg := s[eIdx+1] == '-'
	exp := 0
	for i := eIdx + 2; i < len(s); i++ {
		exp = exp*10 + int(s[i]-'0')
	}
	if expNeg {
		exp = -exp
	}

	// Extract raw digits without '.'
	var digits [24]byte
	dLen := 0
	digits[0] = s[0]
	dLen = 1
	if eIdx > 2 && s[1] == '.' {
		copy(digits[1:], s[2:eIdx])
		dLen += eIdx - 2
	}

	kk := exp + 1 // value = 0.digits * 10^kk
	switch {
	case dLen <= kk && kk <= 16:
		dst = append(dst, digits[:dLen]...)
		for i := 0; i < kk-dLen; i++ {
			dst = append(dst, '0')
		}
		dst = append(dst, '.', '0')
	case 0 < kk && kk < dLen:
		dst = append(dst, digits[:kk]...)
		dst = append(dst, '.')
		dst = append(dst, digits[kk:dLen]...)
	case -5 < kk && kk <= 0:
		dst = append(dst, '0', '.')
		for i := 0; i < -kk; i++ {
			dst = append(dst, '0')
		}
		dst = append(dst, digits[:dLen]...)
	default:
		dst = append(dst, digits[0])
		if dLen > 1 {
			dst = append(dst, '.')
			dst = append(dst, digits[1:dLen]...)
		}
		dst = append(dst, 'e')
		dst = strconv.AppendInt(dst, int64(kk-1), 10)
	}
	return dst
}

// AppendUiAmount appends the exact Solana JSON `uiAmount` token derived from
// (amount, decimals). When amount == 0:
//   - isTokenBalance == true  -> "null"
//   - isTokenBalance == false -> "0.0"
func AppendUiAmount(dst []byte, amount uint64, decimals uint8, isTokenBalance bool) []byte {
	if amount == 0 {
		if isTokenBalance {
			return append(dst, "null"...)
		}
		return append(dst, "0.0"...)
	}
	f := float64(amount) / pow10F64(decimals)
	return AppendRyuF64(dst, f)
}

// AppendUiAmountString appends the exact Solana JSON `uiAmountString` content
// (without surrounding quotes) derived from (amount, decimals).
func AppendUiAmountString(dst []byte, amount uint64, decimals uint8) []byte {
	if amount == 0 {
		return append(dst, '0')
	}
	if decimals == 0 {
		return strconv.AppendUint(dst, amount, 10)
	}
	var numBuf [24]byte
	digits := strconv.AppendUint(numBuf[:0], amount, 10)
	dec := int(decimals)

	if len(digits) <= dec {
		// Trim trailing zeros from digits
		end := len(digits)
		for end > 0 && digits[end-1] == '0' {
			end--
		}
		dst = append(dst, '0', '.')
		for i := 0; i < dec-len(digits); i++ {
			dst = append(dst, '0')
		}
		return append(dst, digits[:end]...)
	}

	split := len(digits) - dec
	frac := digits[split:]
	fEnd := len(frac)
	for fEnd > 0 && frac[fEnd-1] == '0' {
		fEnd--
	}
	dst = append(dst, digits[:split]...)
	if fEnd > 0 {
		dst = append(dst, '.')
		dst = append(dst, frac[:fEnd]...)
	}
	return dst
}

const lowerHex = "0123456789abcdef"

// AppendSerdeJSONString appends s wrapped in quotes using Rust serde_json escaping:
// no HTML escaping of '<', '>', '&'; raw UTF-8 preserved; lowercase \u00xx for control chars.
func AppendSerdeJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', lowerHex[c>>4], lowerHex[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}
