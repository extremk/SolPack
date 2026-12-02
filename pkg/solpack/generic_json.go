package solpack

import (
	"bytes"
	"fmt"
	"strconv"
)

// Compact lossless binary JSON value encoder/decoder used for:
//  1) Rare/future parsed instruction shapes (PI_GENERIC)
//  2) Any unexpected/future fields in block/tx/meta/accountKeys/tokenBalances (fallback_generic)
//
// It preserves exact JSON token bytes (including exact number formatting, raw string
// escape sequences, key order if ever non-sorted, etc.) while compressing canonical
// 32-byte Base58 pubkeys via PubkeyRef and exact uiTokenAmount objects via (amount, decimals).

const (
	gTagNull          byte = 0
	gTagFalse         byte = 1
	gTagTrue          byte = 2
	gTagUint64        byte = 3
	gTagRawNumber     byte = 4
	gTagRawString     byte = 5 // raw JSON inner bytes between quotes
	gTagPubkeyRef     byte = 6 // canonical 32B Base58 pubkey encoded via PubkeyRef
	gTagUiTokenAmount byte = 7 // exact [amount,decimals,uiAmount,uiAmountString] with non-null 0.0 uiAmount (parsed.info)
	gTagUiTokenBal    byte = 8 // exact [amount,decimals,uiAmount,uiAmountString] with null-on-0 uiAmount (tokenBalances)
	gTagArray         byte = 9
	gTagObject        byte = 10
)

// PubkeyRefEncoder resolves a canonical 32B pubkey (or block-local index + global GID)
// to either a tx-local uint8 index (<255) or 0xFF + uvarint(globalDictID).
// Uses flat stamped arrays indexed by localIdx and gid to eliminate per-tx map clearing/hashing.
type PubkeyRefEncoder struct {
	GlobalID map[[32]byte]uint32

	localStamp []uint32
	localIdx   []uint8
	curStamp   uint32

	gidStamp []uint32
	gidIdx   []uint8
	curGIDSt uint32
}

// NewPubkeyRefEncoder initializes a fast stamped PubkeyRefEncoder for V7 hot paths.
func NewPubkeyRefEncoder(globalID map[[32]byte]uint32, numGlobalPKs int) *PubkeyRefEncoder {
	return &PubkeyRefEncoder{
		GlobalID: globalID,
		gidStamp: make([]uint32, numGlobalPKs),
		gidIdx:   make([]uint8, numGlobalPKs),
	}
}

// ResetTxLocal resets the O(1) flat stamped tables for a new transaction.
func (e *PubkeyRefEncoder) ResetTxLocal(localPKCount int) {
	if localPKCount > len(e.localStamp) {
		n := localPKCount
		if n < 256 {
			n = 256
		}
		e.localStamp = make([]uint32, n)
		e.localIdx = make([]uint8, n)
		e.curStamp = 1
	} else {
		e.curStamp++
		if e.curStamp == 0 {
			clear(e.localStamp)
			e.curStamp = 1
		}
	}
	e.curGIDSt++
	if e.curGIDSt == 0 {
		clear(e.gidStamp)
		e.curGIDSt = 1
	}
}

// SetLocal records the first tx accountKey index (<255) for a block-local pubkey & global GID.
func (e *PubkeyRefEncoder) SetLocal(localIdx uint32, gid uint32, akIdx uint8) {
	if akIdx >= 0xFF {
		return
	}
	if int(localIdx) < len(e.localStamp) && e.localStamp[localIdx] != e.curStamp {
		e.localStamp[localIdx] = e.curStamp
		e.localIdx[localIdx] = akIdx
	}
	if int(gid) < len(e.gidStamp) && e.gidStamp[gid] != e.curGIDSt {
		e.gidStamp[gid] = e.curGIDSt
		e.gidIdx[gid] = akIdx
	}
}

// LookupLocal returns the tx accountKey index (<255) for a block-local pubkey index in O(1).
func (e *PubkeyRefEncoder) LookupLocal(localIdx uint32) (uint8, bool) {
	if e.curStamp != 0 && int(localIdx) < len(e.localStamp) && e.localStamp[localIdx] == e.curStamp {
		return e.localIdx[localIdx], true
	}
	return 0xFF, false
}

// WriteLocalPubkey writes a PubkeyRef using the O(1) block-local stamped table (zero map lookups).
func (e *PubkeyRefEncoder) WriteLocalPubkey(w *ByteWriter, localIdx uint32, gid uint32) {
	if e != nil && e.curStamp != 0 && int(localIdx) < len(e.localStamp) && e.localStamp[localIdx] == e.curStamp {
		w.PutByte(e.localIdx[localIdx])
		return
	}
	w.PutByte(0xFF)
	w.WriteUvarint(uint64(gid))
}

// WritePubkey writes a PubkeyRef from a raw [32]byte pubkey (used by GenericJSON and ReturnData).
func (e *PubkeyRefEncoder) WritePubkey(w *ByteWriter, pk [32]byte) {
	if e != nil && e.GlobalID != nil {
		gid := e.GlobalID[pk]
		if e.curGIDSt != 0 && int(gid) < len(e.gidStamp) && e.gidStamp[gid] == e.curGIDSt {
			w.PutByte(e.gidIdx[gid])
			return
		}
		w.PutByte(0xFF)
		w.WriteUvarint(uint64(gid))
		return
	}
	w.PutByte(0xFF)
	w.WriteUvarint(0)
}

// PubkeyRefDecoder resolves a PubkeyRef back to a global dict ID or Base58 string
// using only TxAKGIDs + GlobalStrs (zero per-tx AccountKeyStrs allocation).
type PubkeyRefDecoder struct {
	TxAKGIDs   []uint32 // global dict IDs for current tx's accountKeys
	GlobalStrs []string // pre-resolved Base58 strings for global pubkey dict
}

func (d *PubkeyRefDecoder) ReadPubkeyString(r *ByteReader) (string, error) {
	tag, err := r.ReadByte()
	if err != nil {
		return "", err
	}
	if tag != 0xFF {
		idx := int(tag)
		if idx < len(d.TxAKGIDs) {
			gid := d.TxAKGIDs[idx]
			if int(gid) >= len(d.GlobalStrs) {
				return "", fmt.Errorf("solpack: global pubkey id %d out of range (%d)", gid, len(d.GlobalStrs))
			}
			return d.GlobalStrs[gid], nil
		}
		return "", fmt.Errorf("solpack: tx accountKey index %d out of range (%d)", idx, len(d.TxAKGIDs))
	}
	gid, err := r.ReadUvarint()
	if err != nil {
		return "", err
	}
	if gid >= uint64(len(d.GlobalStrs)) {
		return "", fmt.Errorf("solpack: global pubkey id %d out of range (%d)", gid, len(d.GlobalStrs))
	}
	return d.GlobalStrs[gid], nil
}

// ReadPubkeyGID reads a PubkeyRef and returns its global pubkey dict ID.
func (d *PubkeyRefDecoder) ReadPubkeyGID(r *ByteReader) (uint32, error) {
	tag, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	if tag != 0xFF {
		idx := int(tag)
		if idx >= len(d.TxAKGIDs) {
			return 0, fmt.Errorf("solpack: tx accountKey index %d out of range (%d)", idx, len(d.TxAKGIDs))
		}
		return d.TxAKGIDs[idx], nil
	}
	gid, err := r.ReadUvarint()
	if err != nil {
		return 0, err
	}
	if gid >= uint64(len(d.GlobalStrs)) {
		return 0, fmt.Errorf("solpack: global pubkey id %d out of range (%d)", gid, len(d.GlobalStrs))
	}
	return uint32(gid), nil
}

// ReadPubkeyGIDWithIdx returns the decoded global dict ID and tx-local index (-1 if global escape).
func (d *PubkeyRefDecoder) ReadPubkeyGIDWithIdx(r *ByteReader) (gid uint32, txIdx int, err error) {
	tag, err := r.ReadByte()
	if err != nil {
		return 0, -1, err
	}
	if tag != 0xFF {
		idx := int(tag)
		if idx >= len(d.TxAKGIDs) {
			return 0, -1, fmt.Errorf("solpack: tx accountKey index %d out of range (%d)", idx, len(d.TxAKGIDs))
		}
		return d.TxAKGIDs[idx], idx, nil
	}
	gidU, err := r.ReadUvarint()
	if err != nil {
		return 0, -1, err
	}
	if gidU >= uint64(len(d.GlobalStrs)) {
		return 0, -1, fmt.Errorf("solpack: global pubkey id %d out of range (%d)", gidU, len(d.GlobalStrs))
	}
	return uint32(gidU), -1, nil
}

// EncodeGenericJSON parses a single compact JSON value from raw and writes its lossless
// compact binary representation to w.
func EncodeGenericJSON(w *ByteWriter, raw []byte, pkEnc *PubkeyRefEncoder) error {
	p := jsonCursor{src: raw}
	p.skipWS()
	return encodeGenericValue(w, &p, pkEnc)
}

// ScanGenericJSONPubkeys walks a raw JSON value and calls fn for every canonical 32B Base58
// pubkey string encountered, so the global pubkey dict includes all pubkeys inside generic values.
func ScanGenericJSONPubkeys(raw []byte, fn func([32]byte)) {
	p := jsonCursor{src: raw}
	p.skipWS()
	scanGenericValuePubkeys(&p, fn)
}

func scanGenericValuePubkeys(p *jsonCursor, fn func([32]byte)) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return
	}
	switch p.src[p.pos] {
	case '"':
		inner, ok := p.readRawStringInner()
		if ok && len(inner) >= 32 && len(inner) <= 44 && bytes.IndexByte(inner, '\\') < 0 {
			if pk, ok := DecodeBase5832(inner); ok {
				fn(pk)
			}
		}
	case '[':
		p.pos++
		p.skipWS()
		if p.pos < len(p.src) && p.src[p.pos] == ']' {
			p.pos++
			return
		}
		for p.pos < len(p.src) {
			scanGenericValuePubkeys(p, fn)
			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.src) && p.src[p.pos] == ']' {
				p.pos++
			}
			return
		}
	case '{':
		p.pos++
		p.skipWS()
		if p.pos < len(p.src) && p.src[p.pos] == '}' {
			p.pos++
			return
		}
		for p.pos < len(p.src) {
			p.skipWS()
			_, _ = p.readRawStringInner()
			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == ':' {
				p.pos++
			}
			scanGenericValuePubkeys(p, fn)
			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.src) && p.src[p.pos] == '}' {
				p.pos++
			}
			return
		}
	default:
		_, _ = p.skipPrimitive()
	}
}

func encodeGenericValue(w *ByteWriter, p *jsonCursor, pkEnc *PubkeyRefEncoder) error {
	p.skipWS()
	if p.pos >= len(p.src) {
		return ErrTruncated
	}
	c := p.src[p.pos]
	switch c {
	case 'n':
		if p.pos+4 <= len(p.src) && string(p.src[p.pos:p.pos+4]) == "null" {
			p.pos += 4
			w.PutByte(gTagNull)
			return nil
		}
		return fmt.Errorf("solpack: invalid null token in generic json")
	case 'f':
		if p.pos+5 <= len(p.src) && string(p.src[p.pos:p.pos+5]) == "false" {
			p.pos += 5
			w.PutByte(gTagFalse)
			return nil
		}
		return fmt.Errorf("solpack: invalid false token in generic json")
	case 't':
		if p.pos+4 <= len(p.src) && string(p.src[p.pos:p.pos+4]) == "true" {
			p.pos += 4
			w.PutByte(gTagTrue)
			return nil
		}
		return fmt.Errorf("solpack: invalid true token in generic json")
	case '"':
		inner, ok := p.readRawStringInner()
		if !ok {
			return ErrTruncated
		}
		if pkEnc != nil && len(inner) >= 32 && len(inner) <= 44 && bytes.IndexByte(inner, '\\') < 0 {
			if pk, ok := DecodeBase5832(inner); ok {
				if _, exists := pkEnc.GlobalID[pk]; exists {
					w.PutByte(gTagPubkeyRef)
					pkEnc.WritePubkey(w, pk)
					return nil
				}
			}
		}
		w.PutByte(gTagRawString)
		w.WriteLenBytes(inner)
		return nil
	case '[':
		p.pos++
		p.skipWS()
		w.PutByte(gTagArray)
		if p.pos < len(p.src) && p.src[p.pos] == ']' {
			p.pos++
			w.WriteUvarint(0)
			return nil
		}
		// Collect element slices first so we know exact length
		var stackElems [8][]byte
		elems := stackElems[:0]
		for {
			p.skipWS()
			start := p.pos
			if err := p.skipValue(); err != nil {
				return err
			}
			elems = append(elems, p.src[start:p.pos])
			p.skipWS()
			if p.pos >= len(p.src) {
				return ErrTruncated
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.src[p.pos] == ']' {
				p.pos++
				break
			}
			return fmt.Errorf("solpack: unexpected char %q in generic array", p.src[p.pos])
		}
		w.WriteUvarint(uint64(len(elems)))
		for _, el := range elems {
			sub := jsonCursor{src: el}
			if err := encodeGenericValue(w, &sub, pkEnc); err != nil {
				return err
			}
		}
		return nil
	case '{':
		// Fast check if this object is an exact uiTokenAmount:
		// {"amount":"...","decimals":D,"uiAmount":...,"uiAmountString":"..."}
		savedPos := p.pos
		if amt, dec, isTB, ok := tryParseExactUiTokenAmount(p); ok {
			if isTB {
				w.PutByte(gTagUiTokenBal)
			} else {
				w.PutByte(gTagUiTokenAmount)
			}
			w.WriteUvarint(amt)
			w.PutByte(dec)
			return nil
		}
		p.pos = savedPos

		p.pos++
		p.skipWS()
		w.PutByte(gTagObject)
		if p.pos < len(p.src) && p.src[p.pos] == '}' {
			p.pos++
			w.WriteUvarint(0)
			return nil
		}
		type kv struct {
			key []byte
			val []byte
		}
		var stackPairs [8]kv
		pairs := stackPairs[:0]
		for {
			p.skipWS()
			k, ok := p.readRawStringInner()
			if !ok {
				return ErrTruncated
			}
			p.skipWS()
			if p.pos >= len(p.src) || p.src[p.pos] != ':' {
				return fmt.Errorf("solpack: expected ':' in generic object")
			}
			p.pos++
			p.skipWS()
			vStart := p.pos
			if err := p.skipValue(); err != nil {
				return err
			}
			pairs = append(pairs, kv{key: k, val: p.src[vStart:p.pos]})
			p.skipWS()
			if p.pos >= len(p.src) {
				return ErrTruncated
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.src[p.pos] == '}' {
				p.pos++
				break
			}
			return fmt.Errorf("solpack: unexpected char %q in generic object", p.src[p.pos])
		}
		w.WriteUvarint(uint64(len(pairs)))
		for _, pair := range pairs {
			w.WriteLenBytes(pair.key)
			sub := jsonCursor{src: pair.val}
			if err := encodeGenericValue(w, &sub, pkEnc); err != nil {
				return err
			}
		}
		return nil
	default:
		// Number
		tok, ok := p.skipPrimitive()
		if !ok {
			return ErrTruncated
		}
		// Check if canonical non-negative uint64 (no leading zeros except "0", digits only)
		if u, ok := parseCanonicalUint64Bytes(tok); ok {
			w.PutByte(gTagUint64)
			w.WriteUvarint(u)
			return nil
		}
		w.PutByte(gTagRawNumber)
		w.WriteLenBytes(tok)
		return nil
	}
}

func parseCanonicalUint64Bytes(b []byte) (uint64, bool) {
	n := len(b)
	if n == 0 || n > 20 {
		return 0, false
	}
	if n > 1 && b[0] == '0' {
		return 0, false
	}
	var v uint64
	for i := 0; i < n; i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > (18446744073709551615-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func parseCanonicalInt64Bytes(b []byte) (int64, bool) {
	n := len(b)
	if n == 0 || n > 20 {
		return 0, false
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
		if n == 1 {
			return 0, false
		}
		if b[1] == '0' {
			return 0, false // "-0" or "-01" is not canonical int64
		}
	} else if n > 1 && b[0] == '0' {
		return 0, false
	}
	var v uint64
	for ; i < n; i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > (9223372036854775808-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	if neg {
		if v > 9223372036854775808 {
			return 0, false
		}
		if v == 9223372036854775808 {
			return -9223372036854775808, true
		}
		return -int64(v), true
	}
	if v > 9223372036854775807 {
		return 0, false
	}
	return int64(v), true
}

func tryParseExactUiTokenAmount(p *jsonCursor) (uint64, uint8, bool, bool) {
	if p.pos >= len(p.src) || p.src[p.pos] != '{' {
		return 0, 0, false, false
	}
	p.pos++
	p.skipWS()
	var amtRaw, uiAmtRaw, uiStrRaw []byte
	var decVal uint64
	// Expect exact ASCII sorted keys: amount, decimals, uiAmount, uiAmountString
	for i := 0; i < 4; i++ {
		if i > 0 {
			p.skipWS()
			if p.pos >= len(p.src) || p.src[p.pos] != ',' {
				return 0, 0, false, false
			}
			p.pos++
		}
		p.skipWS()
		k, ok := p.readRawStringInner()
		if !ok {
			return 0, 0, false, false
		}
		p.skipWS()
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return 0, 0, false, false
		}
		p.pos++
		p.skipWS()
		switch i {
		case 0:
			if string(k) != "amount" {
				return 0, 0, false, false
			}
			v, ok := p.readRawStringInner()
			if !ok {
				return 0, 0, false, false
			}
			amtRaw = v
		case 1:
			if string(k) != "decimals" {
				return 0, 0, false, false
			}
			tok, ok := p.skipPrimitive()
			if !ok {
				return 0, 0, false, false
			}
			u, ok := parseCanonicalUint64Bytes(tok)
			if !ok || u > 255 {
				return 0, 0, false, false
			}
			decVal = u
		case 2:
			if string(k) != "uiAmount" {
				return 0, 0, false, false
			}
			tok, ok := p.skipPrimitive()
			if !ok {
				return 0, 0, false, false
			}
			uiAmtRaw = tok
		case 3:
			if string(k) != "uiAmountString" {
				return 0, 0, false, false
			}
			v, ok := p.readRawStringInner()
			if !ok {
				return 0, 0, false, false
			}
			uiStrRaw = v
		}
	}
	p.skipWS()
	if p.pos >= len(p.src) || p.src[p.pos] != '}' {
		return 0, 0, false, false
	}
	p.pos++

	amt, ok := parseCanonicalUint64Bytes(amtRaw)
	if !ok {
		return 0, 0, false, false
	}
	dec := uint8(decVal)
	var chkBuf [64]byte
	if !bytes.Equal(AppendUiAmountString(chkBuf[:0], amt, dec), uiStrRaw) {
		return 0, 0, false, false
	}
	if bytes.Equal(AppendUiAmount(chkBuf[:0], amt, dec, false), uiAmtRaw) {
		return amt, dec, false, true
	}
	if amt == 0 && bytes.Equal(uiAmtRaw, []byte("null")) {
		return amt, dec, true, true
	}
	return 0, 0, false, false
}

// DecodeGenericJSON appends the exact JSON bytes for one generic value read from r to dst.
func DecodeGenericJSON(dst []byte, r *ByteReader, pkDec *PubkeyRefDecoder) ([]byte, error) {
	tag, err := r.ReadByte()
	if err != nil {
		return dst, err
	}
	switch tag {
	case gTagNull:
		return append(dst, "null"...), nil
	case gTagFalse:
		return append(dst, "false"...), nil
	case gTagTrue:
		return append(dst, "true"...), nil
	case gTagUint64:
		u, err := r.ReadUvarint()
		if err != nil {
			return dst, err
		}
		return strconv.AppendUint(dst, u, 10), nil
	case gTagRawNumber:
		b, err := r.ReadLenBytes()
		if err != nil {
			return dst, err
		}
		return append(dst, b...), nil
	case gTagRawString:
		b, err := r.ReadLenBytes()
		if err != nil {
			return dst, err
		}
		dst = append(dst, '"')
		dst = append(dst, b...)
		dst = append(dst, '"')
		return dst, nil
	case gTagPubkeyRef:
		s, err := pkDec.ReadPubkeyString(r)
		if err != nil {
			return dst, err
		}
		dst = append(dst, '"')
		dst = append(dst, s...)
		dst = append(dst, '"')
		return dst, nil
	case gTagUiTokenAmount, gTagUiTokenBal:
		amt, err := r.ReadUvarint()
		if err != nil {
			return dst, err
		}
		dec, err := r.ReadByte()
		if err != nil {
			return dst, err
		}
		dst = appendUiTokenAmountJSON(dst, amt, dec, tag == gTagUiTokenBal)
		return dst, nil
	case gTagArray:
		n, err := r.ReadUvarint()
		if err != nil {
			return dst, err
		}
		dst = append(dst, '[')
		for i := uint64(0); i < n; i++ {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst, err = DecodeGenericJSON(dst, r, pkDec)
			if err != nil {
				return dst, err
			}
		}
		dst = append(dst, ']')
		return dst, nil
	case gTagObject:
		n, err := r.ReadUvarint()
		if err != nil {
			return dst, err
		}
		dst = append(dst, '{')
		for i := uint64(0); i < n; i++ {
			if i > 0 {
				dst = append(dst, ',')
			}
			k, err := r.ReadLenBytes()
			if err != nil {
				return dst, err
			}
			dst = append(dst, '"')
			dst = append(dst, k...)
			dst = append(dst, '"', ':')
			dst, err = DecodeGenericJSON(dst, r, pkDec)
			if err != nil {
				return dst, err
			}
		}
		dst = append(dst, '}')
		return dst, nil
	default:
		return dst, fmt.Errorf("solpack: unknown generic json tag %d", tag)
	}
}

func appendUiTokenAmountJSON(dst []byte, amount uint64, decimals uint8, isTokenBalance bool) []byte {
	dst = append(dst, `{"amount":"`...)
	dst = strconv.AppendUint(dst, amount, 10)
	dst = append(dst, `","decimals":`...)
	dst = strconv.AppendUint(dst, uint64(decimals), 10)
	dst = append(dst, `,"uiAmount":`...)
	dst = AppendUiAmount(dst, amount, decimals, isTokenBalance)
	dst = append(dst, `,"uiAmountString":"`...)
	dst = AppendUiAmountString(dst, amount, decimals)
	dst = append(dst, `"}`...)
	return dst
}
