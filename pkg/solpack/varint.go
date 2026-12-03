package solpack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"sort"
)

var (
	ErrTruncated    = errors.New("solpack: unexpected end of section data")
	ErrVarintOvfl   = errors.New("solpack: varint overflow")
	ErrInvalidMagic = errors.New("solpack: invalid magic header")
	ErrUnsupported  = errors.New("solpack: unsupported format version")
)

// ZigZagEncode maps signed int64 to unsigned uint64 so small-magnitude negative
// and positive numbers have small unsigned encodings.
func ZigZagEncode(v int64) uint64 {
	return uint64((v << 1) ^ (v >> 63))
}

// ZigZagDecode reverses ZigZagEncode.
func ZigZagDecode(u uint64) int64 {
	return int64((u >> 1) ^ -(u & 1))
}

// AppendUvarint appends an unsigned LEB128 varint to dst.
func AppendUvarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

// AppendSvarint appends a zigzag-encoded signed varint to dst.
func AppendSvarint(dst []byte, v int64) []byte {
	return AppendUvarint(dst, ZigZagEncode(v))
}

// AppendBytes appends a uvarint length prefix followed by b.
func AppendBytes(dst []byte, b []byte) []byte {
	dst = AppendUvarint(dst, uint64(len(b)))
	return append(dst, b...)
}

// AppendString appends a uvarint length prefix followed by s.
func AppendString(dst []byte, s string) []byte {
	dst = AppendUvarint(dst, uint64(len(s)))
	return append(dst, s...)
}

// ByteWriter is a lightweight append-only byte buffer for section encoding.
type ByteWriter struct {
	Buf []byte
}

func NewByteWriter(capHint int) *ByteWriter {
	return &ByteWriter{Buf: make([]byte, 0, capHint)}
}

func (w *ByteWriter) PutByte(b byte) {
	w.Buf = append(w.Buf, b)
}

func (w *ByteWriter) WriteBytesRaw(b []byte) {
	w.Buf = append(w.Buf, b...)
}

func (w *ByteWriter) WriteUvarint(v uint64) {
	w.Buf = AppendUvarint(w.Buf, v)
}

func (w *ByteWriter) WriteSvarint(v int64) {
	w.Buf = AppendSvarint(w.Buf, v)
}

func (w *ByteWriter) WriteLenBytes(b []byte) {
	w.Buf = AppendBytes(w.Buf, b)
}

func (w *ByteWriter) WriteLenString(s string) {
	w.Buf = AppendString(w.Buf, s)
}

func (w *ByteWriter) WriteUint16LE(v uint16) {
	w.Buf = binary.LittleEndian.AppendUint16(w.Buf, v)
}

// ByteReader is a zero-allocation cursor over a byte slice.
type ByteReader struct {
	Data []byte
	Pos  int
}

func NewByteReader(data []byte) *ByteReader {
	return &ByteReader{Data: data}
}

func (r *ByteReader) Remaining() int {
	return len(r.Data) - r.Pos
}

func (r *ByteReader) ReadByte() (byte, error) {
	if r.Pos >= len(r.Data) {
		return 0, ErrTruncated
	}
	b := r.Data[r.Pos]
	r.Pos++
	return b, nil
}

func (r *ByteReader) ReadUvarint() (uint64, error) {
	var x uint64
	var s uint
	data := r.Data
	pos := r.Pos
	n := len(data)
	for i := 0; pos < n; i++ {
		b := data[pos]
		pos++
		if b < 0x80 {
			if i > 9 || (i == 9 && b > 1) {
				return 0, ErrVarintOvfl
			}
			r.Pos = pos
			return x | uint64(b)<<s, nil
		}
		x |= uint64(b&0x7f) << s
		s += 7
	}
	return 0, ErrTruncated
}

func (r *ByteReader) ReadSvarint() (int64, error) {
	u, err := r.ReadUvarint()
	if err != nil {
		return 0, err
	}
	return ZigZagDecode(u), nil
}

func (r *ByteReader) ReadBytesRaw(n int) ([]byte, error) {
	if n < 0 || r.Pos+n > len(r.Data) {
		return nil, ErrTruncated
	}
	out := r.Data[r.Pos : r.Pos+n]
	r.Pos += n
	return out, nil
}

func (r *ByteReader) ReadLenBytes() ([]byte, error) {
	ln, err := r.ReadUvarint()
	if err != nil {
		return nil, err
	}
	if ln > uint64(len(r.Data)-r.Pos) {
		return nil, ErrTruncated
	}
	out := r.Data[r.Pos : r.Pos+int(ln)]
	r.Pos += int(ln)
	return out, nil
}

func (r *ByteReader) ReadLenString() (string, error) {
	b, err := r.ReadLenBytes()
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *ByteReader) ReadUint16LE() (uint16, error) {
	if r.Pos+2 > len(r.Data) {
		return 0, io.ErrUnexpectedEOF
	}
	v := binary.LittleEndian.Uint16(r.Data[r.Pos:])
	r.Pos += 2
	return v, nil
}

// binScanner is a unified zero-allocation sticky-error binary cursor shared across
// all section decoders (replacing per-section blkScan/rdScan/piScan helpers).
type binScanner struct {
	b   []byte
	pos int
	err error
}

func newBinScanner(b []byte) binScanner {
	return binScanner{b: b}
}

func (s *binScanner) rem() int {
	return len(s.b) - s.pos
}

func (s *binScanner) u8() uint8 {
	if s.err != nil {
		return 0
	}
	if s.pos >= len(s.b) {
		s.err = io.ErrUnexpectedEOF
		return 0
	}
	v := s.b[s.pos]
	s.pos++
	return v
}

func (s *binScanner) u16() uint16 {
	if s.err != nil {
		return 0
	}
	if s.pos+2 > len(s.b) {
		s.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.LittleEndian.Uint16(s.b[s.pos:])
	s.pos += 2
	return v
}

func (s *binScanner) u32() uint32 {
	if s.err != nil {
		return 0
	}
	if s.pos+4 > len(s.b) {
		s.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.LittleEndian.Uint32(s.b[s.pos:])
	s.pos += 4
	return v
}

func (s *binScanner) u64() uint64 {
	if s.err != nil {
		return 0
	}
	if s.pos+8 > len(s.b) {
		s.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.LittleEndian.Uint64(s.b[s.pos:])
	s.pos += 8
	return v
}

func (s *binScanner) uvarint() uint64 {
	if s.err != nil {
		return 0
	}
	b := s.b
	pos := s.pos
	n := len(b)
	if pos < n {
		if v := b[pos]; v < 0x80 {
			s.pos = pos + 1
			return uint64(v)
		}
	}
	var x uint64
	var shift uint
	for i := 0; pos < n; i++ {
		c := b[pos]
		pos++
		if c < 0x80 {
			if i > 9 || (i == 9 && c > 1) {
				s.err = ErrVarintOvfl
				return 0
			}
			s.pos = pos
			return x | uint64(c)<<shift
		}
		x |= uint64(c&0x7f) << shift
		shift += 7
	}
	s.err = io.ErrUnexpectedEOF
	return 0
}

func (s *binScanner) svarint() int64 {
	u := s.uvarint()
	if s.err != nil {
		return 0
	}
	return ZigZagDecode(u)
}

func (s *binScanner) bytes(n int) []byte {
	if s.err != nil {
		return nil
	}
	if n < 0 || s.pos+n > len(s.b) {
		s.err = io.ErrUnexpectedEOF
		return nil
	}
	out := s.b[s.pos : s.pos+n]
	s.pos += n
	return out
}

// BitWriter packs single-bit flags LSB-first into a contiguous byte slice.
type BitWriter struct {
	Buf   []byte
	cur   byte
	nbits uint8
}

func NewBitWriter(capBytes int) *BitWriter {
	return &BitWriter{Buf: make([]byte, 0, capBytes)}
}

func (bw *BitWriter) WriteBit(b uint8) {
	if b != 0 {
		bw.cur |= 1 << bw.nbits
	}
	bw.nbits++
	if bw.nbits == 8 {
		bw.Buf = append(bw.Buf, bw.cur)
		bw.cur = 0
		bw.nbits = 0
	}
}

func (bw *BitWriter) Finish() []byte {
	if bw.nbits > 0 {
		bw.Buf = append(bw.Buf, bw.cur)
		bw.cur = 0
		bw.nbits = 0
	}
	return bw.Buf
}

// BitReader reads single-bit flags LSB-first from a byte slice.
type BitReader struct {
	Data   []byte
	bitPos int
}

func NewBitReader(data []byte) *BitReader {
	return &BitReader{Data: data}
}

func (br *BitReader) ReadBit() (uint8, error) {
	byteIdx := br.bitPos >> 3
	if byteIdx >= len(br.Data) {
		return 0, ErrTruncated
	}
	bit := (br.Data[byteIdx] >> uint(br.bitPos&7)) & 1
	br.bitPos++
	return bit, nil
}

// PackSubStreams concatenates multiple homogeneous sub-streams inside one section
// using a compact uvarint header (count + lengths) followed by contiguous payloads.
func PackSubStreams(streams ...[]byte) []byte {
	total := 16 + len(streams)*8
	for _, s := range streams {
		total += len(s)
	}
	w := NewByteWriter(total)
	w.WriteUvarint(uint64(len(streams)))
	for _, s := range streams {
		w.WriteUvarint(uint64(len(s)))
	}
	for _, s := range streams {
		if len(s) > 0 {
			w.WriteBytesRaw(s)
		}
	}
	return w.Buf
}

// UnpackSubStreams splits a sub-stream-packed section into exact zero-copy slices.
func UnpackSubStreams(data []byte, wantCount int) ([][]byte, error) {
	r := NewByteReader(data)
	n, err := r.ReadUvarint()
	if err != nil {
		return nil, err
	}
	if int(n) != wantCount {
		return nil, fmt.Errorf("solpack: substream count mismatch: got %d want %d", n, wantCount)
	}
	lens := make([]int, wantCount)
	for i := 0; i < wantCount; i++ {
		ln, err := r.ReadUvarint()
		if err != nil {
			return nil, err
		}
		if ln > uint64(r.Remaining()) {
			return nil, ErrTruncated
		}
		lens[i] = int(ln)
	}
	out := make([][]byte, wantCount)
	for i := 0; i < wantCount; i++ {
		b, err := r.ReadBytesRaw(lens[i])
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// BitBufWriter packs arbitrary-width (0..64 bit) LSB-first bit payloads.
type BitBufWriter struct {
	Buf []byte
	acc uint64
	nb  uint
}

func NewBitBufWriter(capBytes int) *BitBufWriter {
	return &BitBufWriter{Buf: make([]byte, 0, capBytes)}
}

func (w *BitBufWriter) WriteBits(v uint64, n uint) {
	if n == 0 {
		return
	}
	if n > 32 {
		w.WriteBits(v, 32)
		w.WriteBits(v>>32, n-32)
		return
	}
	v &= (uint64(1) << n) - 1
	w.acc |= v << w.nb
	w.nb += n
	for w.nb >= 8 {
		w.Buf = append(w.Buf, byte(w.acc))
		w.acc >>= 8
		w.nb -= 8
	}
}

func (w *BitBufWriter) WriteUnary(q uint32) {
	for q >= 32 {
		w.WriteBits(0, 32)
		q -= 32
	}
	if q > 0 {
		w.WriteBits(0, uint(q))
	}
	w.WriteBits(1, 1)
}

func (w *BitBufWriter) Finish() []byte {
	if w.nb > 0 {
		w.Buf = append(w.Buf, byte(w.acc))
		w.acc = 0
		w.nb = 0
	}
	return w.Buf
}

// BitBufReader reads arbitrary-width (0..64 bit) LSB-first bit payloads.
type BitBufReader struct {
	Data []byte
	pos  int
	acc  uint64
	nb   uint
}

func NewBitBufReader(data []byte) *BitBufReader {
	return &BitBufReader{Data: data}
}

func (r *BitBufReader) ReadBits(n uint) (uint64, error) {
	if n == 0 {
		return 0, nil
	}
	if n > 32 {
		lo, err := r.ReadBits(32)
		if err != nil {
			return 0, err
		}
		hi, err := r.ReadBits(n - 32)
		if err != nil {
			return 0, err
		}
		return lo | (hi << 32), nil
	}
	for r.nb < n {
		if r.pos >= len(r.Data) {
			return 0, ErrTruncated
		}
		r.acc |= uint64(r.Data[r.pos]) << r.nb
		r.pos++
		r.nb += 8
	}
	v := r.acc & ((uint64(1) << n) - 1)
	r.acc >>= n
	r.nb -= n
	return v, nil
}

func (r *BitBufReader) ReadUnary() (uint32, error) {
	var q uint32
	for {
		b, err := r.ReadBits(1)
		if err != nil {
			return 0, err
		}
		if b != 0 {
			return q, nil
		}
		q++
	}
}

// =============================================================================
// Hybrid Top-K + Optional Rent6960 + 10^k + BitLen/(L-1) Balance Codecs
// =============================================================================

var decPows = [...]uint64{
	1, 10, 100, 1000, 10000, 100000, 1000000, 10000000, 100000000, 1000000000,
	10000000000, 100000000000, 1000000000000, 10000000000000, 100000000000000,
	1000000000000000, 10000000000000000, 100000000000000000, 1000000000000000000,
	10000000000000000000,
}

func stripDecTrailing(v uint64) (m uint64, k int) {
	if v == 0 {
		return 0, 0
	}
	m = v
	for m%10 == 0 {
		m /= 10
		k++
	}
	return m, k
}

// EncodeHybridU64 encodes unsigned uint64 values into a zstd-friendly meta blob
// (top-32 common table + 1B tags + escape pairs) and a raw white-noise LSB bit payload.
func EncodeHybridU64(vals []uint64) (meta, bitPay []byte) {
	hist := make(map[uint64]int, 4096)
	for _, v := range vals {
		hist[v]++
	}
	type kv struct {
		v uint64
		c int
	}
	kvs := make([]kv, 0, len(hist))
	for v, c := range hist {
		if c >= 4 {
			kvs = append(kvs, kv{v, c})
		}
	}
	sort.Slice(kvs, func(i, j int) bool {
		if kvs[i].c != kvs[j].c {
			return kvs[i].c > kvs[j].c
		}
		return kvs[i].v < kvs[j].v
	})
	if len(kvs) > 32 {
		kvs = kvs[:32]
	}
	cMap := make(map[uint64]uint8, len(kvs))
	wHdr := NewByteWriter(256)
	wHdr.WriteUvarint(uint64(len(kvs)))
	for i, x := range kvs {
		cMap[x.v] = uint8(i)
		wHdr.WriteUvarint(x.v)
	}
	wTag := NewByteWriter(len(vals))
	wEsc := NewByteWriter(len(vals)/16 + 8)
	bw := NewBitBufWriter(len(vals)*4 + 16)
	for _, v := range vals {
		if cid, ok := cMap[v]; ok {
			wTag.PutByte(cid)
			continue
		}
		m, k := stripDecTrailing(v)
		if k < 3 {
			m, k = v, 0
		}
		L := bits.Len64(m)
		if k == 0 {
			wTag.PutByte(byte(32 + L))
		} else if k == 3 && L >= 1 && L <= 30 {
			wTag.PutByte(byte(186 + L))
		} else if k == 6 && L >= 1 && L <= 20 {
			wTag.PutByte(byte(216 + L))
		} else if k == 9 && L >= 1 && L <= 18 {
			wTag.PutByte(byte(236 + L))
		} else {
			wTag.PutByte(255)
			wEsc.PutByte(byte(k))
			wEsc.PutByte(byte(L))
		}
		if L > 1 {
			bw.WriteBits(m, uint(L-1))
		}
	}
	return PackSubStreams(wHdr.Buf, wTag.Buf, wEsc.Buf), bw.Finish()
}

// DecodeHybridU64 reverses EncodeHybridU64.
func DecodeHybridU64(meta, bitPay []byte) ([]uint64, error) {
	subs, err := UnpackSubStreams(meta, 3)
	if err != nil {
		return nil, err
	}
	rHdr := NewByteReader(subs[0])
	nc, err := rHdr.ReadUvarint()
	if err != nil {
		return nil, err
	}
	if nc > 32 {
		return nil, fmt.Errorf("solpack: invalid hybridU64 common count %d", nc)
	}
	common := make([]uint64, nc)
	for i := uint64(0); i < nc; i++ {
		v, err := rHdr.ReadUvarint()
		if err != nil {
			return nil, err
		}
		common[i] = v
	}
	tags := subs[1]
	esc := subs[2]
	br := NewBitBufReader(bitPay)
	ePos := 0
	out := make([]uint64, len(tags))
	for i, t := range tags {
		if t < 32 {
			if int(t) >= len(common) {
				return nil, fmt.Errorf("solpack: hybridU64 common tag %d out of range", t)
			}
			out[i] = common[t]
			continue
		}
		var k, L int
		if t <= 96 {
			k, L = 0, int(t-32)
		} else if t >= 187 && t <= 216 {
			k, L = 3, int(t-186)
		} else if t >= 217 && t <= 236 {
			k, L = 6, int(t-216)
		} else if t >= 237 && t <= 254 {
			k, L = 9, int(t-236)
		} else if t == 255 {
			if ePos+2 > len(esc) {
				return nil, ErrTruncated
			}
			k = int(esc[ePos])
			L = int(esc[ePos+1])
			ePos += 2
		} else {
			return nil, fmt.Errorf("solpack: invalid hybridU64 tag %d", t)
		}
		if k >= len(decPows) || L > 64 {
			return nil, fmt.Errorf("solpack: invalid hybridU64 k=%d L=%d", k, L)
		}
		var m uint64
		if L > 0 {
			lo, err := br.ReadBits(uint(L - 1))
			if err != nil {
				return nil, err
			}
			m = (uint64(1) << uint(L-1)) | lo
		}
		out[i] = m * decPows[k]
	}
	return out, nil
}

// EncodeHybridI64 encodes signed int64 values into a zstd-friendly meta blob
// (top-64 common table + optional Rent6960 + 1B tags + escape/rent) and a raw white-noise bit payload.
func EncodeHybridI64(vals []int64, useRent bool) (meta, bitPay []byte) {
	hist := make(map[int64]int, 4096)
	for _, v := range vals {
		hist[v]++
	}
	type kv struct {
		v int64
		c int
	}
	kvs := make([]kv, 0, len(hist))
	for v, c := range hist {
		if c >= 4 {
			kvs = append(kvs, kv{v, c})
		}
	}
	sort.Slice(kvs, func(i, j int) bool {
		if kvs[i].c != kvs[j].c {
			return kvs[i].c > kvs[j].c
		}
		return kvs[i].v < kvs[j].v
	})
	if len(kvs) > 64 {
		kvs = kvs[:64]
	}
	cMap := make(map[int64]uint8, len(kvs))
	wHdr := NewByteWriter(512)
	wHdr.WriteUvarint(uint64(len(kvs)))
	for i, x := range kvs {
		cMap[x.v] = uint8(i)
		wHdr.WriteSvarint(x.v)
	}
	wTag := NewByteWriter(len(vals))
	wEsc := NewByteWriter(len(vals)/16 + 8)
	wRent := NewByteWriter(len(vals)/16 + 8)
	bw := NewBitBufWriter(len(vals)*4 + 16)
	for _, sv := range vals {
		if cid, ok := cMap[sv]; ok {
			wTag.PutByte(cid)
			continue
		}
		if useRent && sv != 0 && sv%6960 == 0 {
			wTag.PutByte(254)
			wRent.WriteSvarint(sv / 6960)
			continue
		}
		var neg byte
		var uv uint64
		if sv < 0 {
			neg = 1
			uv = uint64(0) - uint64(sv)
		} else {
			uv = uint64(sv)
		}
		m, k := stripDecTrailing(uv)
		if k < 3 {
			m, k = uv, 0
		}
		L := bits.Len64(m)
		if k == 0 && L <= 63 {
			if neg == 0 {
				wTag.PutByte(byte(64 + L))
			} else {
				wTag.PutByte(byte(128 + L))
			}
		} else if k == 3 && L >= 1 && L <= 15 {
			wTag.PutByte(byte(222 + int(neg)*15 + (L - 1)))
		} else {
			wTag.PutByte(255)
			wEsc.PutByte((neg << 7) | byte(k))
			wEsc.PutByte(byte(L))
		}
		if L > 1 {
			bw.WriteBits(m, uint(L-1))
		}
	}
	return PackSubStreams(wHdr.Buf, wTag.Buf, wEsc.Buf, wRent.Buf), bw.Finish()
}

// DecodeHybridI64 reverses EncodeHybridI64.
func DecodeHybridI64(meta, bitPay []byte) ([]int64, error) {
	subs, err := UnpackSubStreams(meta, 4)
	if err != nil {
		return nil, err
	}
	rHdr := NewByteReader(subs[0])
	nc, err := rHdr.ReadUvarint()
	if err != nil {
		return nil, err
	}
	if nc > 64 {
		return nil, fmt.Errorf("solpack: invalid hybridI64 common count %d", nc)
	}
	common := make([]int64, nc)
	for i := uint64(0); i < nc; i++ {
		v, err := rHdr.ReadSvarint()
		if err != nil {
			return nil, err
		}
		common[i] = v
	}
	tags := subs[1]
	esc := subs[2]
	rRent := NewByteReader(subs[3])
	br := NewBitBufReader(bitPay)
	ePos := 0
	out := make([]int64, len(tags))
	for i, t := range tags {
		if t < 64 {
			if int(t) >= len(common) {
				return nil, fmt.Errorf("solpack: hybridI64 common tag %d out of range", t)
			}
			out[i] = common[t]
			continue
		}
		if t == 254 {
			q, err := rRent.ReadSvarint()
			if err != nil {
				return nil, err
			}
			out[i] = q * 6960
			continue
		}
		var neg byte
		var k, L int
		if t < 128 {
			neg, k, L = 0, 0, int(t-64)
		} else if t < 192 {
			neg, k, L = 1, 0, int(t-128)
		} else if t >= 222 && t < 252 {
			d := int(t - 222)
			neg, k, L = byte(d/15), 3, (d%15)+1
		} else if t == 255 {
			if ePos+2 > len(esc) {
				return nil, ErrTruncated
			}
			b0 := esc[ePos]
			neg = b0 >> 7
			k = int(b0 & 0x7F)
			L = int(esc[ePos+1])
			ePos += 2
		} else {
			return nil, fmt.Errorf("solpack: invalid hybridI64 tag %d", t)
		}
		if k >= len(decPows) || L > 64 {
			return nil, fmt.Errorf("solpack: invalid hybridI64 k=%d L=%d", k, L)
		}
		var m uint64
		if L > 0 {
			lo, err := br.ReadBits(uint(L - 1))
			if err != nil {
				return nil, err
			}
			m = (uint64(1) << uint(L-1)) | lo
		}
		uv := m * decPows[k]
		if neg != 0 {
			out[i] = int64(uint64(0) - uv)
		} else {
			out[i] = int64(uv)
		}
	}
	return out, nil
}
