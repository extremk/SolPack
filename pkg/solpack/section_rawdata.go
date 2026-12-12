package solpack

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
)

// =============================================================================
// SLPK v11 Section 11: SecRawInstrData
// =============================================================================

var (
	anchorEmitCPIDisc = [8]byte{0xe4, 0x45, 0xa5, 0x2e, 0x51, 0xcb, 0x9a, 0x1d}
	rdPow10Table      = [8]uint64{1, 10, 100, 1000, 10000, 100000, 1000000, 10000000}
	rdCommonBps       = [21]uint64{0, 5, 10, 15, 20, 25, 30, 50, 100, 150, 200, 250, 300, 400, 500, 750, 1000, 1500, 2000, 3000, 5000}
	rdInvBps          = [6]uint64{5, 10, 15, 20, 25, 30}
)

func rdFirstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func rdScannersErr(ss []binScanner) error {
	for i := range ss {
		if ss[i].err != nil {
			return ss[i].err
		}
	}
	return nil
}

func rdBpsPred(ref uint64, bi int, isUp bool) uint64 {
	num, den := uint64(10000), uint64(10000)
	if bi < len(rdCommonBps) {
		if isUp {
			num = 10000 + rdCommonBps[bi]
		} else {
			num = 10000 - rdCommonBps[bi]
		}
	} else {
		den = 10000 - rdInvBps[bi-len(rdCommonBps)]
	}
	if hi, lo := bits.Mul64(ref, num); hi < den {
		q, _ := bits.Div64(hi, lo, den)
		return q
	}
	return 0
}

func rdBestBps(v, ref uint64, isUp bool) (bestBi int, bestAbs uint64, bestSigned int64) {
	bestBi = -1
	if ref == 0 {
		return
	}
	nCand := len(rdCommonBps)
	if isUp {
		nCand += len(rdInvBps)
	}
	for bi := 0; bi < nCand; bi++ {
		p := rdBpsPred(ref, bi, isUp)
		if d := absDiffU64(v, p); bestBi < 0 || d < bestAbs {
			bestBi, bestAbs, bestSigned = bi, d, int64(v-p)
			if d == 0 {
				return
			}
		}
	}
	return
}

func isAnchorEmitCPI(d []byte) bool {
	return len(d) >= 16 && binary.LittleEndian.Uint64(d[:8]) == binary.LittleEndian.Uint64(anchorEmitCPIDisc[:])
}

func isAllZero32(b []byte) bool {
	return (binary.LittleEndian.Uint64(b[0:8]) | binary.LittleEndian.Uint64(b[8:16]) |
		binary.LittleEndian.Uint64(b[16:24]) | binary.LittleEndian.Uint64(b[24:32])) == 0
}

func u64BitCost(v uint64) int {
	if v == 0 {
		return 1
	}
	return bits.Len64(v) + 1
}

func rdAccIdx(accs []uint8, s int) int {
	if s < len(accs) && accs[s] != 0xFF {
		return int(accs[s])
	}
	return -1
}

func rdFNV64(b []byte) uint64 {
	var h uint64 = 14695981039346656037
	for _, c := range b {
		h = (h ^ uint64(c)) * 1099511628211
	}
	return h
}

func rdMulDiv10k(a, b uint64, ceil bool) uint64 {
	hi, lo := bits.Mul64(a, b)
	if ceil {
		var c uint64
		lo, c = bits.Add64(lo, 9999, 0)
		hi += c
	}
	if hi >= 10000 {
		return 0
	}
	q, _ := bits.Div64(hi, lo, 10000)
	return q
}

func rdProgInnerKey(pg uint32, parentRawIdx int) uint32 {
	return (pg << 1) | uint32(b2u8(parentRawIdx >= 0))
}

func rdFillOrd(ord []int, n int) []int {
	ord = slices.Grow(ord[:0], n)[:n]
	for i := 0; i < n; i++ {
		ord[i] = i
	}
	return ord
}

func rdMakeOrd(n int) []int { return rdFillOrd(nil, n) }

func rdAllocTopRaw(topN int, stack *[64]int) []int {
	s := stack[:0]
	if topN <= len(stack) {
		s = stack[:topN]
	} else {
		s = make([]int, topN)
	}
	for i := range s {
		s[i] = -1
	}
	return s
}

func rdRadixSortU32(ord, tmp []int, ks []uint32) {
	n := len(ord)
	if n < 64 {
		for i := 1; i < n; i++ {
			oi, ki, j := ord[i], ks[ord[i]], i-1
			for j >= 0 && ks[ord[j]] > ki {
				ord[j+1], j = ord[j], j-1
			}
			ord[j+1] = oi
		}
		return
	}
	var cnt [4][256]int
	for _, idx := range ord {
		k := ks[idx]
		cnt[0][k&0xFF]++
		cnt[1][(k>>8)&0xFF]++
		cnt[2][(k>>16)&0xFF]++
		cnt[3][k>>24]++
	}
	src, dst, swaps := ord, tmp[:n], 0
	for pass := 0; pass < 4; pass++ {
		c, sh := &cnt[pass], uint(pass)*8
		if c[(ks[src[0]]>>sh)&0xFF] == n {
			continue
		}
		sum := 0
		for b := 0; b < 256; b++ {
			c[b], sum = sum, sum+c[b]
		}
		for _, idx := range src {
			b := (ks[idx] >> sh) & 0xFF
			dst[c[b]], c[b] = idx, c[b]+1
		}
		src, dst, swaps = dst, src, swaps+1
	}
	if swaps&1 != 0 {
		copy(ord, src)
	}
}

type rdLenBkt struct {
	l    int
	idxs []int
}

func rdGroupByLen(progIdxs [][]int, nextLen func(idx int) int) []rdLenBkt {
	totN := 0
	for pr := range progIdxs {
		totN += len(progIdxs[pr])
	}
	if totN == 0 {
		return nil
	}
	lens, slab := make([]int, totN), make([]int, totN)
	cnt, rank := make(map[int]int, 16), make(map[int]int, 16)
	var out []rdLenBkt
	var ls []int
	lOff, sOff := 0, 0
	for pr := range progIdxs {
		idxs := progIdxs[pr]
		if len(idxs) == 0 {
			continue
		}
		clear(cnt)
		ls = ls[:0]
		for i, idx := range idxs {
			l := nextLen(idx)
			lens[lOff+i] = l
			if cnt[l] == 0 {
				ls = append(ls, l)
			}
			cnt[l]++
		}
		slices.Sort(ls)
		base := len(out)
		clear(rank)
		for r, l := range ls {
			c := cnt[l]
			rank[l], out, sOff = base+r, append(out, rdLenBkt{l, slab[sOff : sOff : sOff+c]}), sOff+c
		}
		for i, idx := range idxs {
			b := rank[lens[lOff+i]]
			out[b].idxs = append(out[b].idxs, idx)
		}
		lOff += len(idxs)
	}
	return out
}

func rdRunParLPT(n, workers int, weight func(int) int64, fn func(wi, idx int)) {
	if n == 0 {
		return
	}
	ord, ws := rdMakeOrd(n), make([]int64, n)
	for i := 0; i < n; i++ {
		ws[i] = weight(i)
	}
	sort.Slice(ord, func(i, j int) bool {
		if ws[ord[i]] != ws[ord[j]] {
			return ws[ord[i]] > ws[ord[j]]
		}
		return ord[i] < ord[j]
	})
	nw := min(workers, n)
	if nw <= 1 {
		for _, idx := range ord {
			fn(0, idx)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(nw)
	for wi := 0; wi < nw; wi++ {
		go func(wi int) {
			defer wg.Done()
			for qi := int(next.Add(1) - 1); qi < n; qi = int(next.Add(1) - 1) {
				fn(wi, ord[qi])
			}
		}(wi)
	}
	wg.Wait()
}

// =============================================================================
// 1. ZERO-COPY POD ACCOUNT ACCESS, 256-SLOT EARLY-EXIT METAPOOL & FAST PK LOOKUP
// =============================================================================

type rdPodTx struct {
	tx                *CompactTx
	preBals, postBals []uint64
	tbs               []CompactTB
	instrs            []CompactInstr
	inGrps            []CompactInnerGrp
	payloads          []CompactParsedPayload
}

type rdTxSource struct {
	arenas []*StripeArena
	txLocs []rdTxLoc
	out    *DecodedArchive
	txMap  []uint32
}

func (s *rdTxSource) at(denseTx uint32) rdPodTx {
	if o := s.out; o != nil {
		return rdPodTx{&o.Txs[s.txMap[denseTx]], o.PreBals, o.PostBals, o.TBs, o.Instrs, o.InGrps, o.ParsedPayloads}
	}
	loc := s.txLocs[denseTx]
	a := s.arenas[loc.ai]
	return rdPodTx{&a.Txs[loc.ti], a.PreBals, a.PostBals, a.TBs, a.Instrs, a.InGrps, a.ParsedPayloads}
}

func (p rdPodTx) tbFind(start uint32, cnt uint16, aiU uint32, sorted bool) (uint64, bool) {
	end := start + uint32(cnt)
	if sorted {
		for i := start; i < end; i++ {
			if e := &p.tbs[i]; e.AccountIndex >= aiU {
				if e.AccountIndex == aiU {
					return e.Amount, true
				}
				return 0, false
			}
		}
		return 0, false
	}
	var val uint64
	found := false
	for i := start; i < end; i++ {
		if e := &p.tbs[i]; e.Flags&TBFlagRawFallback == 0 && e.AccountIndex == aiU {
			val, found = e.Amount, true
		}
	}
	return val, found
}

func (p rdPodTx) hasBals(accIdx int) bool {
	nAK := int(p.tx.AKCount)
	return accIdx >= 0 && accIdx < nAK && int(p.tx.BalStart)+nAK <= len(p.preBals) && int(p.tx.BalStart)+nAK <= len(p.postBals)
}

func (p rdPodTx) acctVal(accIdx int, kind uint8) (uint64, bool) {
	if !p.hasBals(accIdx) {
		return 0, false
	}
	tx, bi, sorted := p.tx, p.tx.BalStart+uint32(accIdx), p.tx.Flags&TxFlagTBUnunified == 0
	switch kind {
	case 3:
		return p.preBals[bi], true
	case 4:
		return p.postBals[bi], true
	case 5:
		return absDiffU64(p.postBals[bi], p.preBals[bi]), true
	case 0:
		return p.tbFind(tx.PreTBStart, tx.PreTBCount, uint32(accIdx), sorted)
	case 1:
		return p.tbFind(tx.PostTBStart, tx.PostTBCount, uint32(accIdx), sorted)
	default:
		preV, ok0 := p.tbFind(tx.PreTBStart, tx.PreTBCount, uint32(accIdx), sorted)
		postV, ok1 := p.tbFind(tx.PostTBStart, tx.PostTBCount, uint32(accIdx), sorted)
		if !ok0 && !ok1 {
			return 0, false
		}
		return absDiffU64(postV, preV), true
	}
}

func (p rdPodTx) acctAll6(accIdx int) (v [6]uint64, mask uint8) {
	if !p.hasBals(accIdx) {
		return v, 0
	}
	tx, bi, sorted := p.tx, p.tx.BalStart+uint32(accIdx), p.tx.Flags&TxFlagTBUnunified == 0
	v[3], v[4] = p.preBals[bi], p.postBals[bi]
	v[5], mask = absDiffU64(v[4], v[3]), 0x38
	preV, ok0 := p.tbFind(tx.PreTBStart, tx.PreTBCount, uint32(accIdx), sorted)
	postV, ok1 := p.tbFind(tx.PostTBStart, tx.PostTBCount, uint32(accIdx), sorted)
	if ok0 || ok1 {
		v[0], v[1], v[2], mask = preV, postV, absDiffU64(postV, preV), mask|4|b2u8(ok0)|(b2u8(ok1)<<1)
	}
	return v, mask
}

func (p rdPodTx) acctAbsDOrBal(accIdx int) (uint64, bool) {
	if v, ok := p.acctVal(accIdx, 2); ok && v > 0 {
		return v, true
	}
	return p.acctVal(accIdx, 5)
}

type rdPoolSlot struct {
	txIdx, off uint32
	n          uint16
	full       bool
}

type rdMetaPoolCache struct {
	seenKey [512]uint64
	seenGen [512]uint16
	curGen  uint16
	slab    []uint64
	slots   [256]rdPoolSlot
}

func (c *rdMetaPoolCache) init() {
	for i := range c.slots {
		c.slots[i].txIdx = InvalidGID
	}
}

func (c *rdMetaPoolCache) buildInto(src *rdTxSource, denseTx uint32, dst []uint64, limit int, stopVal uint64) (poolLen int, foundStop bool) {
	p := src.at(denseTx)
	tx, nAK := p.tx, int(p.tx.AKCount)
	var preBal, postBal []uint64
	if int(tx.BalStart)+nAK <= len(p.preBals) && int(tx.BalStart)+nAK <= len(p.postBals) {
		preBal, postBal = p.preBals[tx.BalStart:tx.BalStart+uint32(nAK)], p.postBals[tx.BalStart:tx.BalStart+uint32(nAK)]
	}
	nPre, nPost := min(len(preBal), 65535), min(len(postBal), 65535)
	preTBs, postTBs := p.tbs[tx.PreTBStart:tx.PreTBStart+uint32(tx.PreTBCount)], p.tbs[tx.PostTBStart:tx.PostTBStart+uint32(tx.PostTBCount)]

	if c.curGen++; c.curGen == 0 {
		clear(c.seenGen[:])
		c.curGen = 1
	}
	gen := c.curGen
	addUniq := func(v uint64) bool {
		if v == 0 {
			return false
		}
		for h := (v * 11400714819323198485) >> 55; ; h = (h + 1) & 511 {
			if c.seenGen[h] != gen {
				c.seenGen[h], c.seenKey[h], dst[poolLen], poolLen = gen, v, v, poolLen+1
				if stopVal != 0 && v == stopVal {
					foundStop = true
					return true
				}
				return poolLen >= limit
			}
			if c.seenKey[h] == v {
				return false
			}
		}
	}

	if (len(preTBs) > 0 || len(postTBs) > 0) && nPre > 0 {
		if tx.Flags&TxFlagTBUnunified == 0 {
			for i, j := 0, 0; i < len(preTBs) || j < len(postTBs); {
				var preV, postV uint64
				if j >= len(postTBs) || (i < len(preTBs) && preTBs[i].AccountIndex < postTBs[j].AccountIndex) {
					preV, i = preTBs[i].Amount, i+1
				} else if i >= len(preTBs) || postTBs[j].AccountIndex < preTBs[i].AccountIndex {
					postV, j = postTBs[j].Amount, j+1
				} else {
					preV, postV, i, j = preTBs[i].Amount, postTBs[j].Amount, i+1, j+1
				}
				if addUniq(absDiffU64(postV, preV)) {
					return
				}
			}
		} else {
			type tbEnt struct {
				ai        uint32
				pre, post uint64
			}
			var tbStack [64]tbEnt
			tbList := tbStack[:0]
			for pass, arr := range [2][]CompactTB{preTBs, postTBs} {
				for i := range arr {
					if e := &arr[i]; e.Flags&TBFlagRawFallback == 0 && int(e.AccountIndex) < nPre {
						j := slices.IndexFunc(tbList, func(t tbEnt) bool { return t.ai == e.AccountIndex })
						if j < 0 {
							j, tbList = len(tbList), append(tbList, tbEnt{ai: e.AccountIndex})
						}
						if pass == 0 {
							tbList[j].pre = e.Amount
						} else {
							tbList[j].post = e.Amount
						}
					}
				}
			}
			slices.SortFunc(tbList, func(a, b tbEnt) int {
				if a.ai < b.ai {
					return -1
				}
				return 1
			})
			for i := range tbList {
				if addUniq(absDiffU64(tbList[i].post, tbList[i].pre)) {
					return
				}
			}
		}
		for _, arr := range [2][]CompactTB{preTBs, postTBs} {
			for i := range arr {
				if arr[i].Flags&TBFlagRawFallback == 0 && addUniq(arr[i].Amount) {
					return
				}
			}
		}
	}
	for k := 0; k < min(nPre, nPost); k++ {
		if addUniq(absDiffU64(postBal[k], preBal[k])) {
			return
		}
	}
	for _, arr := range [2][]uint64{preBal[:nPre], postBal[:nPost]} {
		for _, b := range arr {
			if addUniq(b) {
				return
			}
		}
	}
	checkIns := func(ins *CompactInstr) bool {
		if ins.IsParsed() {
			switch ins.Tag {
			case PTTransferChecked, PTSysCreateAccount, PTSysTransfer, PTBurn, PTTransfer:
				return addUniq(p.payloads[ins.AuxStart].U64A)
			}
		}
		return false
	}
	for j := uint32(0); j < uint32(tx.TopInsCount); j++ {
		if checkIns(&p.instrs[tx.TopInsStart+j]) {
			return
		}
	}
	for g := uint32(0); g < uint32(tx.InGrpCount); g++ {
		grp := &p.inGrps[tx.InGrpStart+g]
		for k := uint32(0); k < uint32(grp.InsCount); k++ {
			if checkIns(&p.instrs[grp.InsStart+k]) {
				return
			}
		}
	}
	return
}

func (c *rdMetaPoolCache) fillSlot(src *rdTxSource, denseTx uint32, limit int, stopVal uint64, markFull bool) (off, n int, found bool) {
	if len(c.slab)+limit > 16384 {
		c.slab = c.slab[:0]
		c.init()
	}
	off = len(c.slab)
	c.slab = slices.Grow(c.slab, limit)[:off+limit]
	n, found = c.buildInto(src, denseTx, c.slab[off:off+limit], limit, stopVal)
	c.slab, c.slots[denseTx&255] = c.slab[:off+n], rdPoolSlot{denseTx, uint32(off), uint16(n), markFull || (!found && stopVal != 0) || (stopVal == 0 && n < limit)}
	return
}

func (c *rdMetaPoolCache) getFull(src *rdTxSource, denseTx uint32) []uint64 {
	if sl := &c.slots[denseTx&255]; sl.txIdx == denseTx && sl.full {
		return c.slab[sl.off : sl.off+uint32(sl.n)]
	}
	off, n, _ := c.fillSlot(src, denseTx, 254, 0, true)
	return c.slab[off : off+n]
}

func (c *rdMetaPoolCache) findVal(src *rdTxSource, denseTx uint32, val uint64) byte {
	if sl := &c.slots[denseTx&255]; sl.txIdx == denseTx {
		for pi, x := range c.slab[sl.off : sl.off+uint32(sl.n)] {
			if x == val {
				return byte(pi + 1)
			}
		}
		if sl.full {
			return 0
		}
	}
	_, n, found := c.fillSlot(src, denseTx, 254, val, false)
	if found {
		return byte(n)
	}
	return 0
}

func (c *rdMetaPoolCache) getAt(src *rdTxSource, denseTx uint32, targetIdx int) uint64 {
	sl := &c.slots[denseTx&255]
	if sl.txIdx == denseTx && int(sl.n) > targetIdx {
		return c.slab[int(sl.off)+targetIdx]
	}
	limit, full := targetIdx+1, false
	if sl.txIdx == denseTx {
		limit, full = 254, true
	}
	off, n, _ := c.fillSlot(src, denseTx, limit, 0, full)
	if targetIdx < n {
		return c.slab[off+targetIdx]
	}
	return 0
}

type fastPKLookup struct {
	pubkeys [][32]byte
	slots   []uint32
	mask    uint64
}

func newFastPKLookup(pubkeys [][32]byte) *fastPKLookup {
	sz := uint64(1024)
	for sz < uint64(len(pubkeys))*2 {
		sz <<= 1
	}
	f := &fastPKLookup{pubkeys: pubkeys, slots: make([]uint32, sz), mask: sz - 1}
	for gid := range pubkeys {
		if p := &pubkeys[gid]; !isAllZero32(p[:]) {
			h := (binary.LittleEndian.Uint64(p[:8]) ^ binary.LittleEndian.Uint64(p[24:32])) * 11400714819323198485
			for idx := h & f.mask; ; idx = (idx + 1) & f.mask {
				if f.slots[idx] == 0 {
					f.slots[idx] = uint32(gid + 1)
					break
				}
			}
		}
	}
	return f
}

func (f *fastPKLookup) classify32(b []byte) (uint32, uint8) {
	b0, b3 := binary.LittleEndian.Uint64(b[:8]), binary.LittleEndian.Uint64(b[24:32])
	if (b0|b3) == 0 && binary.LittleEndian.Uint64(b[8:16]) == 0 && binary.LittleEndian.Uint64(b[16:24]) == 0 {
		return 0, 1
	}
	for idx := ((b0 ^ b3) * 11400714819323198485) & f.mask; ; idx = (idx + 1) & f.mask {
		s := f.slots[idx]
		if s == 0 {
			return 0, 0
		}
		if p := &f.pubkeys[s-1]; binary.LittleEndian.Uint64(p[:8]) == b0 && binary.LittleEndian.Uint64(p[24:32]) == b3 &&
			binary.LittleEndian.Uint64(p[8:16]) == binary.LittleEndian.Uint64(b[8:16]) &&
			binary.LittleEndian.Uint64(p[16:24]) == binary.LittleEndian.Uint64(b[16:24]) {
			return s - 1, 2
		}
	}
}

func (f *fastPKLookup) lookupNonZero(b []byte) (uint32, bool) {
	gid, kind := f.classify32(b)
	return gid, kind == 2
}

// =============================================================================
// 2. CB2 COMPUTEBUDGET CODEC (RADIX-SORTED SPLIT-DECIMAL; REQUIRED BY STAGE-1 FEE)
// =============================================================================

type rdCBItem struct {
	fpGID uint32
	data  []byte
}

func encodeCB2(items []rdCBItem) []byte {
	n := len(items)
	if n == 0 {
		return nil
	}
	ord, ks := rdMakeOrd(n), make([]uint32, n)
	for i := range items {
		ks[i] = items[i].fpGID
	}
	rdRadixSortU32(ord, make([]int, n), ks)
	w := [9]ByteWriter{
		{Buf: make([]byte, 0, n)}, {Buf: make([]byte, 0, n/2)}, {Buf: make([]byte, 0, n)},
		{Buf: make([]byte, 0, n/2)}, {Buf: make([]byte, 0, n)}, {Buf: make([]byte, 0, n/4)},
		{Buf: make([]byte, 0, n/8)}, {Buf: make([]byte, 0, 64)}, {Buf: make([]byte, 0, 256)},
	}
	var last [4]map[uint32]uint64
	for k := range last {
		last[k] = make(map[uint32]uint64, 1024)
	}
	emitDec := func(k int, fp uint32, v uint64, wE, wM *ByteWriter) {
		if prev, ok := last[k][fp]; ok && prev == v {
			wE.PutByte(8)
			return
		}
		last[k][fp] = v
		e := byte(0)
		for v > 0 && v%10 == 0 && e < 7 {
			v, e = v/10, e+1
		}
		wE.PutByte(e)
		wM.WriteUvarint(v)
	}
	emitDelta := func(k int, fp uint32, v uint64, ww *ByteWriter) {
		ww.WriteUvarint(ZigZagEncode(int64(v - last[k][fp])))
		last[k][fp] = v
	}
	for _, idx := range ord {
		d, fp := items[idx].data, items[idx].fpGID
		switch {
		case len(d) == 5 && d[0] == 2:
			w[0].PutByte(0)
			emitDec(0, fp, uint64(binary.LittleEndian.Uint32(d[1:5])), &w[1], &w[2])
		case len(d) == 9 && d[0] == 3:
			w[0].PutByte(1)
			emitDec(1, fp, binary.LittleEndian.Uint64(d[1:9]), &w[3], &w[4])
		case len(d) == 5 && d[0] == 4:
			w[0].PutByte(2)
			emitDelta(2, fp, uint64(binary.LittleEndian.Uint32(d[1:5])), &w[5])
		case len(d) == 5 && d[0] == 1:
			w[0].PutByte(3)
			emitDelta(3, fp, uint64(binary.LittleEndian.Uint32(d[1:5])), &w[6])
		case len(d) == 9 && d[0] == 2 && binary.LittleEndian.Uint32(d[5:9]) == 0:
			w[0].PutByte(5)
			emitDec(0, fp, uint64(binary.LittleEndian.Uint32(d[1:5])), &w[1], &w[2])
		case len(d) == 9 && d[0] == 1 && binary.LittleEndian.Uint32(d[5:9]) == 0:
			w[0].PutByte(6)
			emitDelta(3, fp, uint64(binary.LittleEndian.Uint32(d[1:5])), &w[6])
		default:
			w[0].PutByte(4)
			w[7].WriteUvarint(uint64(len(d)))
			w[8].WriteBytesRaw(d)
		}
	}
	return PackSubStreams(w[0].Buf, w[1].Buf, w[2].Buf, w[3].Buf, w[4].Buf, w[5].Buf, w[6].Buf, w[7].Buf, w[8].Buf)
}

func decodeCB2(blob []byte, cbInsIdxs, cbFPs []uint32, out *DecodedArchive) error {
	n := len(cbInsIdxs)
	if n == 0 {
		return nil
	}
	subs, err := UnpackSubStreams(blob, 9)
	if err != nil {
		return err
	}
	if len(subs[0]) != n {
		return fmt.Errorf("solpack: cb tag len %d != %d", len(subs[0]), n)
	}
	ord := rdMakeOrd(n)
	rdRadixSortU32(ord, make([]int, n), cbFPs)
	out.RawBytes = slices.Grow(out.RawBytes, n*7)

	var sc [8]binScanner
	for i := range sc {
		sc[i] = newBinScanner(subs[i+1])
	}
	var last [4]map[uint32]uint64
	for k := range last {
		last[k] = make(map[uint32]uint64, 1024)
	}
	var badExpErr error
	decDec := func(k int, fp uint32, sE, sM *binScanner) uint64 {
		e := sE.u8()
		if sE.err != nil {
			return 0
		}
		if e == 8 {
			return last[k][fp]
		}
		if e >= 8 {
			badExpErr = fmt.Errorf("solpack: cb bad exp %d", e)
			return 0
		}
		v := sM.uvarint() * rdPow10Table[e]
		last[k][fp] = v
		return v
	}
	decDelta := func(k int, fp uint32, s *binScanner) uint64 {
		v := last[k][fp] + uint64(ZigZagDecode(s.uvarint()))
		last[k][fp] = v
		return v
	}
	var tmpB [9]byte
	emit := func(insIdx uint32, b []byte) {
		off := uint32(len(out.RawBytes))
		out.RawBytes = append(out.RawBytes, b...)
		out.Instrs[insIdx].DataOff, out.Instrs[insIdx].DataLen = off, uint32(len(b))
	}
	emitU32 := func(insIdx uint32, op byte, v uint32, pad9 bool) {
		tmpB[0] = op
		binary.LittleEndian.PutUint32(tmpB[1:5], v)
		if pad9 {
			binary.LittleEndian.PutUint32(tmpB[5:9], 0)
			emit(insIdx, tmpB[:9])
		} else {
			emit(insIdx, tmpB[:5])
		}
	}
	for ti, origI := range ord {
		insIdx, fp, tg := cbInsIdxs[origI], cbFPs[origI], subs[0][ti]
		switch tg {
		case 0, 5:
			emitU32(insIdx, 2, uint32(decDec(0, fp, &sc[0], &sc[1])), tg == 5)
		case 1:
			tmpB[0] = 3
			binary.LittleEndian.PutUint64(tmpB[1:9], decDec(1, fp, &sc[2], &sc[3]))
			emit(insIdx, tmpB[:9])
		case 2:
			emitU32(insIdx, 4, uint32(decDelta(2, fp, &sc[4])), false)
		case 3, 6:
			emitU32(insIdx, 1, uint32(decDelta(3, fp, &sc[5])), tg == 6)
		case 4:
			emit(insIdx, sc[7].bytes(int(sc[6].uvarint())))
		default:
			return fmt.Errorf("solpack: cb invalid tag %d", tg)
		}
		if badExpErr != nil {
			return badExpErr
		}
	}
	return rdScannersErr(sc[:])
}

// =============================================================================
// 3. SHARED COLUMNAR, PK-COLUMN & KEY-SORT HELPERS
// =============================================================================

type rdPKCol struct {
	gids []uint32
	raws [][32]byte
}

func rdReadPKOffs(s *binScanner) []int {
	offs := make([]int, int(s.uvarint()))
	for i := range offs {
		offs[i] = int(s.uvarint())
	}
	return offs
}

func rdDecodePKTag(sTag, sGlb, sRaw *binScanner, aks []CompactAK, col *rdPKCol, ri int, wantAcc bool) int16 {
	col.gids[ri] = InvalidGID
	tg := sTag.u8()
	if sTag.err != nil {
		return -1
	}
	switch {
	case tg < 252:
		if int(tg) >= len(aks) {
			sTag.err = fmt.Errorf("solpack: pk tag %d >= tx AKs %d", tg, len(aks))
			return -1
		}
		col.gids[ri] = aks[tg].PK
		return int16(tg)
	case tg == 252:
		return -1
	case tg == 253:
		if gid := uint32(sGlb.uvarint()); sGlb.err == nil {
			col.gids[ri] = gid
			if wantAcc {
				if ti, ok := findInTxAKs(aks, gid); ok {
					return int16(ti)
				}
			}
		}
		return -1
	default:
		if raw := sRaw.bytes(32); sRaw.err == nil {
			col.gids[ri] = 0x80000000 | uint32(len(col.raws))
			col.raws = append(col.raws, [32]byte(raw))
		}
		return -1
	}
}

func rdEmitRawPK(txGIDs []uint32, gid uint32, seg []byte, wTag, wGlb, wRaw *ByteWriter) {
	if gid != InvalidGID {
		for ai := 0; ai < min(len(txGIDs), 252); ai++ {
			if txGIDs[ai] == gid {
				wTag.PutByte(byte(ai))
				return
			}
		}
		wTag.PutByte(253)
		wGlb.WriteUvarint(uint64(gid))
	} else if isAllZero32(seg) {
		wTag.PutByte(252)
	} else {
		wTag.PutByte(255)
		wRaw.WriteBytesRaw(seg)
	}
}

func rdStripPKs(dst, src []byte, pkOffs []int) {
	dp, sp := 0, 0
	for _, off := range pkOffs {
		if off > sp {
			dp += copy(dst[dp:], src[sp:off])
		}
		sp = off + 32
	}
	if sp < len(src) {
		copy(dst[dp:], src[sp:])
	}
}

func rdStripBodyRows(nRows, bodyLen int, pkOffs []int, rowAt func(ri int) []byte, slab *[]byte, out *[][]byte) [][]byte {
	*slab = slices.Grow((*slab)[:0], nRows*bodyLen)[:nRows*bodyLen]
	*out = slices.Grow((*out)[:0], nRows)[:nRows]
	for ri := 0; ri < nRows; ri++ {
		dst := (*slab)[ri*bodyLen : (ri+1)*bodyLen]
		rdStripPKs(dst, rowAt(ri), pkOffs)
		(*out)[ri] = dst
	}
	return *out
}

func rdStitchPKCols(dst, body []byte, pkOffs []int, pkCols []rdPKCol, globalPKs [][32]byte, ri int) {
	dp, bp := 0, 0
	for pki, off := range pkOffs {
		if gap := off - dp; gap > 0 {
			copy(dst[dp:off], body[bp:bp+gap])
			bp += gap
		}
		if g := pkCols[pki].gids[ri]; g == InvalidGID {
			clear(dst[off : off+32])
		} else if g&0x80000000 != 0 {
			copy(dst[off:off+32], pkCols[pki].raws[g&0x7FFFFFFF][:])
		} else {
			copy(dst[off:off+32], globalPKs[g][:])
		}
		dp = off + 32
	}
	if dp < len(dst) {
		copy(dst[dp:], body[bp:])
	}
}

func rdWriteColRes(wMeta, wVar, wPay *ByteWriter, res []uint64) {
	totBits, orAll := 0, uint64(0)
	for _, v := range res {
		totBits += u64BitCost(v)
		orAll |= v
	}
	if orAll == 0 {
		wMeta.PutByte(0)
		return
	}
	if totBits <= len(res)*24 {
		wMeta.PutByte(1)
		for _, v := range res {
			wVar.WriteUvarint(v)
		}
		return
	}
	var mask byte
	for p := 0; p < 8; p++ {
		if (orAll>>(uint(p)*8))&0xFF != 0 {
			mask |= 1 << uint(p)
		}
	}
	wMeta.PutByte(2)
	wMeta.PutByte(mask)
	for p := 0; p < 8; p++ {
		if mask&(1<<uint(p)) != 0 {
			sh, base := uint(p)*8, len(wPay.Buf)
			wPay.Buf = slices.Grow(wPay.Buf, len(res))[:base+len(res)]
			out := wPay.Buf[base:]
			for i, v := range res {
				out[i] = byte(v >> sh)
			}
		}
	}
}

func rdReadColResInto(sMeta, sVar, sPay *binScanner, res []uint64) {
	clear(res)
	enc := sMeta.u8()
	if sMeta.err != nil || enc == 0 {
		return
	}
	if enc == 1 {
		for i := range res {
			res[i] = sVar.uvarint()
		}
		return
	}
	am := sMeta.u8()
	for p := 0; p < 8 && sMeta.err == nil && sPay.err == nil; p++ {
		if am&(1<<uint(p)) != 0 {
			if pl, sh := sPay.bytes(len(res)), uint(p)*8; sPay.err == nil {
				for i := range res {
					res[i] |= uint64(pl[i]) << sh
				}
			}
		}
	}
}

func rdStratSample(nRows, maxN int) []int {
	if nRows <= maxN {
		return rdMakeOrd(nRows)
	}
	const nBlk = 16
	blk, out := max(1, maxN/nBlk), make([]int, 0, maxN)
	for b := 0; b < nBlk; b++ {
		start := b * (nRows - blk) / (nBlk - 1)
		for j := 0; j < blk; j++ {
			out = append(out, start+j)
		}
	}
	return out
}

func rdStrideSample(nRows, maxN int) []int {
	if nRows <= maxN {
		return rdMakeOrd(nRows)
	}
	out := make([]int, maxN)
	for i := range out {
		out[i] = i * (nRows - 1) / (maxN - 1)
	}
	return out
}

func rdAnalyzeCols(rows [][]byte, recLen int) ([]bool, []int) {
	nRows, samp := len(rows), rdStrideSample(len(rows), 256)
	isConst, uniqB := make([]bool, recLen), make([]int, recLen)
	for c := 0; c < recLen; c++ {
		var seen [256]bool
		u := 0
		for _, r := range samp {
			if b := rows[r][c]; !seen[b] {
				seen[b], u = true, u+1
			}
		}
		uniqB[c] = u
		if u == 1 {
			v0, allEq := rows[0][c], true
			for ri := 1; ri < nRows; ri++ {
				if rows[ri][c] != v0 {
					allEq = false
					break
				}
			}
			isConst[c] = allEq
		}
	}
	return isConst, uniqB
}

func rdEmitConstAndRem(wMeta, wPay *ByteWriter, rows [][]byte, recLen int, used, isConst []bool, ord []int, ks []uint32) {
	cMask := make([]byte, (recLen+7)/8)
	var constVals []byte
	var varRem []int
	for c := 0; c < recLen; c++ {
		if used != nil && used[c] {
			continue
		}
		if isConst[c] {
			cMask[c/8] |= 1 << uint(c%8)
			constVals = append(constVals, rows[0][c])
		} else {
			varRem = append(varRem, c)
		}
	}
	wMeta.WriteBytesRaw(cMask)
	wMeta.WriteBytesRaw(constVals)
	if len(varRem) == 0 {
		return
	}
	nRows, samp := len(rows), rdStratSample(len(rows), 256)
	need, base := len(varRem)*nRows, len(wPay.Buf)
	wPay.Buf = slices.Grow(wPay.Buf, need)[:base+need]
	dst, p := wPay.Buf[base:], 0

	if len(ks) >= nRows && len(varRem) >= 2 && nRows >= 32 {
		samePairs, xorBits, rawBits := 0, 0, 0
		for si := 1; si < len(samp); si++ {
			if ri := samp[si]; ri == samp[si-1]+1 {
				if i0, i1 := ord[ri-1], ord[ri]; ks[i0] == ks[i1] {
					samePairs++
					for _, c := range varRem {
						rawBits += bits.Len8(rows[i1][c])
						xorBits += bits.Len8(rows[i0][c] ^ rows[i1][c])
					}
				}
			}
		}
		if samePairs*4 >= len(samp) && xorBits*100 < rawBits*85 {
			wMeta.PutByte(2)
			for _, c := range varRem {
				prevK, prevB := ^uint32(0), byte(0)
				for ri, r := range ord {
					k, b := ks[r], rows[r][c]
					if ri > 0 && k == prevK {
						dst[p] = b ^ prevB
					} else {
						dst[p] = b
					}
					p, prevK, prevB = p+1, k, b
				}
			}
			return
		}
	}
	useBT := false
	if len(varRem) >= 2 && nRows >= 4 {
		colEq, pairs := 0, 0
		for si := 1; si < len(samp); si++ {
			if ri := samp[si]; ri == samp[si-1]+1 {
				pairs++
				r0, r1 := rows[ord[ri-1]], rows[ord[ri]]
				for _, c := range varRem {
					if r0[c] == r1[c] {
						colEq++
					}
				}
			}
		}
		den := 4
		if len(ks) >= nRows {
			den = 5
		}
		useBT = pairs > 0 && colEq*den >= pairs*len(varRem)
	}
	if useBT {
		wMeta.PutByte(1)
		for _, c := range varRem {
			for _, r := range ord {
				dst[p], p = rows[r][c], p+1
			}
		}
	} else {
		wMeta.PutByte(0)
		for _, r := range ord {
			row := rows[r]
			for _, c := range varRem {
				dst[p], p = row[c], p+1
			}
		}
	}
}

func rdReadConstAndRem(sMeta, sPay *binScanner, recLen int, used []bool, bodySlab []byte, ord []int, nRows int, ks []uint32) {
	cMask := sMeta.bytes((recLen + 7) / 8)
	if sMeta.err != nil {
		return
	}
	var constCols, varRem []int
	for c := 0; c < recLen; c++ {
		if used != nil && used[c] {
			continue
		}
		if cMask[c/8]&(1<<uint(c%8)) != 0 {
			constCols = append(constCols, c)
		} else {
			varRem = append(varRem, c)
		}
	}
	if len(constCols) > 0 {
		if cVals := sMeta.bytes(len(constCols)); sMeta.err == nil {
			for ci, c := range constCols {
				for ri, v := 0, cVals[ci]; ri < nRows; ri++ {
					bodySlab[ri*recLen+c] = v
				}
			}
		} else {
			return
		}
	}
	if len(varRem) == 0 {
		return
	}
	btFlag, raw := sMeta.u8(), sPay.bytes(len(varRem)*nRows)
	if sMeta.err != nil || sPay.err != nil {
		return
	}
	p := 0
	switch btFlag {
	case 2:
		for _, c := range varRem {
			prevK, prevB := ^uint32(0), byte(0)
			for ri, r := range ord {
				k, b := ks[r], raw[p]
				p++
				if ri > 0 && k == prevK {
					b ^= prevB
				}
				bodySlab[r*recLen+c], prevK, prevB = b, k, b
			}
		}
	case 1:
		for _, c := range varRem {
			for _, r := range ord {
				bodySlab[r*recLen+c], p = raw[p], p+1
			}
		}
	default:
		for _, r := range ord {
			base := r * recLen
			for _, c := range varRem {
				bodySlab[base+c], p = raw[p], p+1
			}
		}
	}
}

// =============================================================================
// 4. LEAN CROSS-LENGTH VEC<FIXEDRECORD> UNROLLING (CONCURRENT DIRECT-TO-RAWBYTES)
// =============================================================================

type rdMainItem struct {
	txIdx, progGID       uint32
	rawIdx, parentRawIdx int
	data                 []byte
}

func rdSortByKeyBytes(ord, tmp []int, keyLen int, bytesAt func(i int) []byte) {
	if keyLen <= 4 {
		ks := make([]uint32, len(ord))
		for i := range ks {
			b, v := bytesAt(i), uint32(0)
			for j := 0; j < keyLen; j++ {
				v = (v << 8) | uint32(b[j])
			}
			ks[i] = v
		}
		rdRadixSortU32(ord, tmp, ks)
		return
	}
	sort.SliceStable(ord, func(i, j int) bool { return bytes.Compare(bytesAt(ord[i]), bytesAt(ord[j])) < 0 })
}

func encodeLeanVecTable(rows [][]byte, recLen int, rowTxIdx []uint32, fast *fastPKLookup, txGIDSlab, txGIDOff []uint32) []byte {
	nRows := len(rows)
	if nRows == 0 || recLen == 0 {
		return nil
	}
	wMeta, wPKTag, wPKGlb, wPKRaw, wPay := NewByteWriter(64), NewByteWriter(nRows), NewByteWriter(64), NewByteWriter(64), NewByteWriter(nRows*recLen/2)

	var pkOffs []int
	if recLen >= 32 && nRows >= 4 {
		step := max(1, nRows/128)
		for off := 0; off+32 <= recLen; off++ {
			hits, tot := 0, 0
			for r := 0; r < nRows; r += step {
				tot++
				if _, ok := fast.lookupNonZero(rows[r][off : off+32]); ok {
					hits++
				}
			}
			if hits*4 >= tot {
				pkOffs, off = append(pkOffs, off), off+31
			}
		}
	}
	wMeta.WriteUvarint(uint64(len(pkOffs)))
	var pk0GIDs []uint32
	if len(pkOffs) > 0 {
		pk0GIDs = make([]uint32, nRows)
	}
	for pki, off := range pkOffs {
		wMeta.WriteUvarint(uint64(off))
		for ri, row := range rows {
			seg, g := row[off:off+32], InvalidGID
			if gid, ok := fast.lookupNonZero(seg); ok {
				g = gid
			}
			txI := rowTxIdx[ri]
			rdEmitRawPK(txGIDSlab[txGIDOff[txI]:txGIDOff[txI+1]], g, seg, wPKTag, wPKGlb, wPKRaw)
			if pki == 0 {
				pk0GIDs[ri] = g
			}
		}
	}
	bodyLen := recLen - 32*len(pkOffs)
	if bodyLen == 0 {
		return PackSubStreams(wMeta.Buf, wPKTag.Buf, wPKGlb.Buf, wPKRaw.Buf, wPay.Buf)
	}
	bodyRows := rows
	if len(pkOffs) > 0 {
		var slab []byte
		var stripped [][]byte
		bodyRows = rdStripBodyRows(nRows, bodyLen, pkOffs, func(ri int) []byte { return rows[ri] }, &slab, &stripped)
	}
	if nRows < 16 {
		wMeta.PutByte(0)
		for _, r := range bodyRows {
			wPay.WriteBytesRaw(r)
		}
		return PackSubStreams(wMeta.Buf, wPKTag.Buf, wPKGlb.Buf, wPKRaw.Buf, wPay.Buf)
	}
	wMeta.PutByte(1)

	isConst, _ := rdAnalyzeCols(bodyRows, bodyLen)
	keyKind, keyOff, keyLen := byte(0), 0, 0
	if nRows >= 32 {
		sN, bestScore, prevRow := min(nRows, 256), 0, make(map[uint64]int, 128)
		scoreKey := func(exclLo, exclHi int, keyFn func(r int) uint64) int {
			clear(prevRow)
			matches, pairs, nCols := 0, 0, 0
			for c := 0; c < bodyLen; c++ {
				if !isConst[c] && (c < exclLo || c >= exclHi) {
					nCols++
				}
			}
			if nCols == 0 {
				return 0
			}
			for r := 0; r < sN; r++ {
				k := keyFn(r)
				if pr, ok := prevRow[k]; ok {
					pairs++
					a, b := bodyRows[pr], bodyRows[r]
					for c := 0; c < bodyLen; c++ {
						if !isConst[c] && (c < exclLo || c >= exclHi) && a[c] == b[c] {
							matches++
						}
					}
				}
				prevRow[k] = r
			}
			if len(prevRow) < 2 || len(prevRow)*4 >= sN*3 || pairs*4 < sN {
				return 0
			}
			return matches * 1000 / (nCols * sN)
		}
		if pk0GIDs != nil {
			if sc := scoreKey(-1, -1, func(r int) uint64 { return uint64(pk0GIDs[r]) }); sc > bestScore {
				bestScore, keyKind = sc, 1
			}
		}
		for _, kl := range [4]int{8, 4, 2, 1} {
			for off := 0; kl <= bodyLen && off <= min(32, bodyLen-kl); off++ {
				if slices.Contains(isConst[off:off+kl], false) {
					if sc := scoreKey(off, off+kl, func(r int) uint64 { return rdFNV64(bodyRows[r][off : off+kl]) }); sc > bestScore {
						bestScore, keyKind, keyOff, keyLen = sc, 2, off, kl
					}
				}
			}
		}
	}
	ord := rdMakeOrd(nRows)
	var keyHash []uint32
	if keyKind != 0 {
		keyHash = make([]uint32, nRows)
		tmp := make([]int, nRows)
		if keyKind == 1 {
			copy(keyHash, pk0GIDs)
			rdRadixSortU32(ord, tmp, pk0GIDs)
		} else {
			for i := 0; i < nRows; i++ {
				keyHash[i] = uint32(rdFNV64(bodyRows[i][keyOff : keyOff+keyLen]))
			}
			rdSortByKeyBytes(ord, tmp, keyLen, func(i int) []byte { return bodyRows[i][keyOff : keyOff+keyLen] })
		}
	}
	wMeta.PutByte(keyKind)
	var used []bool
	if keyKind == 2 {
		wMeta.WriteUvarint(uint64(keyOff))
		wMeta.WriteUvarint(uint64(keyLen))
		used = make([]bool, bodyLen)
		for ri := 0; ri < nRows; ri++ {
			wPay.WriteBytesRaw(bodyRows[ri][keyOff : keyOff+keyLen])
		}
		for p := keyOff; p < keyOff+keyLen; p++ {
			used[p] = true
		}
	}
	rdEmitConstAndRem(wMeta, wPay, bodyRows, bodyLen, used, isConst, ord, keyHash)
	return PackSubStreams(wMeta.Buf, wPKTag.Buf, wPKGlb.Buf, wPKRaw.Buf, wPay.Buf)
}

func decodeLeanVecTable(blob []byte, nRows, recLen int, rowTxIdx []uint32, out *DecodedArchive, txMap []uint32, globalPKs [][32]byte) ([]byte, error) {
	if nRows == 0 || recLen == 0 {
		return nil, nil
	}
	subs, err := UnpackSubStreams(blob, 5)
	if err != nil {
		return nil, err
	}
	sc := [5]binScanner{newBinScanner(subs[0]), newBinScanner(subs[1]), newBinScanner(subs[2]), newBinScanner(subs[3]), newBinScanner(subs[4])}
	pkOffs := rdReadPKOffs(&sc[0])
	if sc[0].err != nil {
		return nil, sc[0].err
	}
	nPK := len(pkOffs)
	pkCols, gidSlab := make([]rdPKCol, nPK), make([]uint32, nPK*nRows)
	for p := 0; p < nPK; p++ {
		col := &pkCols[p]
		col.gids = gidSlab[p*nRows : (p+1)*nRows]
		for ri := 0; ri < nRows; ri++ {
			tx := &out.Txs[txMap[rowTxIdx[ri]]]
			rdDecodePKTag(&sc[1], &sc[2], &sc[3], out.AKs[tx.AKStart:tx.AKStart+uint32(tx.AKCount)], col, ri, false)
		}
		if err := rdScannersErr(sc[1:4]); err != nil {
			return nil, err
		}
	}
	outSlab, bodyLen := make([]byte, nRows*recLen), recLen-32*nPK
	if bodyLen == 0 {
		for ri := 0; ri < nRows; ri++ {
			rdStitchPKCols(outSlab[ri*recLen:(ri+1)*recLen], nil, pkOffs, pkCols, globalPKs, ri)
		}
		return outSlab, nil
	}
	bodySlab := outSlab
	if nPK > 0 {
		bodySlab = make([]byte, nRows*bodyLen)
	}
	if sc[0].u8() == 0 {
		copy(bodySlab, sc[4].bytes(nRows*bodyLen))
	} else {
		keyKind, ord := sc[0].u8(), rdMakeOrd(nRows)
		var used []bool
		var ks []uint32
		if keyKind == 2 {
			keyOff, keyLen := int(sc[0].uvarint()), int(sc[0].uvarint())
			rawK := sc[4].bytes(nRows * keyLen)
			if err := rdFirstErr(sc[0].err, sc[4].err); err != nil {
				return nil, err
			}
			used, ks = make([]bool, bodyLen), make([]uint32, nRows)
			for p := keyOff; p < keyOff+keyLen; p++ {
				used[p] = true
			}
			for ri := 0; ri < nRows; ri++ {
				dst := bodySlab[ri*bodyLen+keyOff : ri*bodyLen+keyOff+keyLen]
				copy(dst, rawK[ri*keyLen:(ri+1)*keyLen])
				ks[ri] = uint32(rdFNV64(dst))
			}
			rdSortByKeyBytes(ord, make([]int, nRows), keyLen, func(i int) []byte { return bodySlab[i*bodyLen+keyOff : i*bodyLen+keyOff+keyLen] })
		} else if keyKind == 1 {
			ks = make([]uint32, nRows)
			for i, g := range pkCols[0].gids {
				if g >= 0x80000000 {
					ks[i] = InvalidGID
				} else {
					ks[i] = g
				}
			}
			rdRadixSortU32(ord, make([]int, nRows), ks)
		}
		rdReadConstAndRem(&sc[0], &sc[4], bodyLen, used, bodySlab, ord, nRows, ks)
	}
	if err := rdFirstErr(sc[0].err, sc[4].err); err != nil {
		return nil, err
	}
	if nPK > 0 {
		for ri := 0; ri < nRows; ri++ {
			rdStitchPKCols(outSlab[ri*recLen:(ri+1)*recLen], bodySlab[ri*bodyLen:(ri+1)*bodyLen], pkOffs, pkCols, globalPKs, ri)
		}
	}
	return outSlab, nil
}

func encodeVecUnroll(items []rdMainItem, fast *fastPKLookup, txGIDSlab, txGIDOff []uint32, workers int) ([]bool, []byte) {
	handled := make([]bool, len(items))
	if len(items) < 64 {
		return handled, []byte{0}
	}
	progKeys, progIdxs := groupRawByProg(len(items), func(i int) uint32 { return rdProgInnerKey(items[i].progGID, items[i].parentRawIdx) })
	type vecGrp struct {
		pg                                 uint32
		disc                               [8]byte
		hdrLen, altHdrLen, tailLen, stride int
		idxs, altIdxs                      []int
	}
	var groups []vecGrp
	type candK struct{ hdr, tail, stride int }
	d8Cnt, votes := make(map[[8]byte]int, 64), make(map[candK]int, 32)
	for pr, pg := range progKeys {
		idxs := progIdxs[pr]
		if len(idxs) < 64 {
			continue
		}
		clear(d8Cnt)
		for _, idx := range idxs {
			if d := items[idx].data; len(d) >= 24 {
				d8Cnt[[8]byte(d[:8])]++
			}
		}
		var keys8 [][8]byte
		for k, c := range d8Cnt {
			if c >= 64 {
				keys8 = append(keys8, k)
			}
		}
		if len(keys8) == 0 {
			continue
		}
		d8Hot := make(map[[8]byte][]int, len(keys8))
		for _, idx := range idxs {
			if d := items[idx].data; len(d) >= 24 {
				if k8 := [8]byte(d[:8]); d8Cnt[k8] >= 64 {
					d8Hot[k8] = append(d8Hot[k8], idx)
				}
			}
		}
		sort.Slice(keys8, func(i, j int) bool { return bytes.Compare(keys8[i][:], keys8[j][:]) < 0 })
		for _, k8 := range keys8 {
			gIdxs, step := d8Hot[k8], max(1, len(d8Hot[k8])/200)
			clear(votes)
			for i := 0; i < len(gIdxs); i += step {
				d := items[gIdxs[i]].data[8:]
				if len(d) < 20 {
					continue
				}
				vote := func(hdr, tail, k, maxS, eqDen int) {
					if body := len(d) - hdr - tail; k >= 2 && k <= 64 && body > 0 && body%k == 0 {
						if s := body / k; s >= 10 && s <= maxS {
							eq := 0
							for c := 0; c < s; c++ {
								if d[hdr+c] == d[hdr+s+c] {
									eq++
								}
							}
							if eq*eqDen >= s {
								votes[candK{hdr, tail, s}]++
							}
						}
					}
				}
				for off := 0; off <= min(24, len(d)-16); off++ {
					k := int(binary.LittleEndian.Uint32(d[off : off+4]))
					vote(off+4, 0, k, 200, 5)
					vote(off+4, 1, k, 200, 5)
				}
				for off := 0; off <= min(20, len(d)-16); off++ {
					vote(off+1, 0, int(d[off]), 128, 4)
				}
			}
			var bestC candK
			bestV := 0
			for ck, v := range votes {
				if v > bestV || (v == bestV && (ck.stride > bestC.stride || (ck.stride == bestC.stride && (ck.hdr < bestC.hdr || (ck.hdr == bestC.hdr && ck.tail < bestC.tail))))) {
					bestV, bestC = v, ck
				}
			}
			if bestV*3 < (len(gIdxs)+step-1)/step {
				continue
			}
			var matched, altMatched []int
			altHdr := bestC.hdr + 17
			for _, idx := range gIdxs {
				d := items[idx].data[8:]
				if body := len(d) - bestC.hdr - bestC.tail; body >= bestC.stride && body%bestC.stride == 0 {
					if k := body / bestC.stride; k >= 1 && k <= 64 && ((bestC.hdr >= 4 && int(binary.LittleEndian.Uint32(d[bestC.hdr-4:bestC.hdr])) == k) || (bestC.hdr >= 1 && int(d[bestC.hdr-1]) == k)) {
						matched = append(matched, idx)
						continue
					}
				}
				if bestC.hdr >= 4 && bestC.tail == 0 {
					if body := len(d) - altHdr; body >= bestC.stride*2 && body%bestC.stride == 0 {
						if k := body / bestC.stride; k >= 2 && k <= 64 && int(binary.LittleEndian.Uint32(d[bestC.hdr-4:bestC.hdr])) == k+1 {
							altMatched = append(altMatched, idx)
						}
					}
				}
			}
			if len(matched)+len(altMatched) < 64 {
				continue
			}
			multiL := len(matched) > 0 && len(altMatched) > 0
			if !multiL {
				src := matched
				if len(src) == 0 {
					src = altMatched
				}
				for _, idx := range src[1:] {
					if len(items[idx].data) != len(items[src[0]].data) {
						multiL = true
						break
					}
				}
			}
			if multiL {
				groups = append(groups, vecGrp{pg, k8, bestC.hdr, altHdr, bestC.tail, bestC.stride, matched, altMatched})
			}
		}
	}
	if len(groups) == 0 {
		return handled, []byte{0}
	}
	progByPG := make(map[uint32][]int, len(progKeys))
	for pr, pg := range progKeys {
		progByPG[pg] = progIdxs[pr]
	}
	grpMasks, grpAll, grpIsAlt := make([][]byte, len(groups)), make([][]int, len(groups)), make([][]bool, len(groups))
	for gi := range groups {
		g := &groups[gi]
		isM, isA := make(map[int]bool, len(g.idxs)), make(map[int]bool, len(g.altIdxs))
		for _, idx := range g.idxs {
			isM[idx] = true
		}
		for _, idx := range g.altIdxs {
			isA[idx] = true
		}
		bw := NewBitWriter(len(progByPG[g.pg])/8 + 4)
		for _, idx := range progByPG[g.pg] {
			if handled[idx] {
				continue
			}
			hit := isM[idx] || isA[idx]
			bw.WriteBit(b2u8(hit))
			if hit {
				handled[idx], grpAll[gi], grpIsAlt[gi] = true, append(grpAll[gi], idx), append(grpIsAlt[gi], isA[idx])
			}
		}
		grpMasks[gi] = bw.Finish()
	}

	packedGrps := make([][]byte, len(groups))
	rdRunParLPT(len(groups), workers, func(gi int) int64 { return int64(len(grpAll[gi])) }, func(_, gi int) {
		g, all, isAlt := &groups[gi], grpAll[gi], grpIsAlt[gi]
		var rows [4][][]byte
		var txs [4][]uint32
		lens := [4]int{g.hdrLen, g.altHdrLen, g.stride, g.tailLen}
		wK, wAltBW, hasAlt := NewByteWriter(len(all)), NewBitWriter(len(all)/8+2), len(g.altIdxs) > 0
		for ai, idx := range all {
			it := &items[idx]
			d, hl := it.data[8:], g.hdrLen
			if hasAlt && isAlt[ai] {
				wAltBW.WriteBit(1)
				hl = g.altHdrLen
				rows[1], txs[1] = append(rows[1], d[:hl]), append(txs[1], it.txIdx)
			} else {
				if hasAlt {
					wAltBW.WriteBit(0)
				}
				rows[0], txs[0] = append(rows[0], d[:hl]), append(txs[0], it.txIdx)
			}
			k := (len(d) - hl - g.tailLen) / g.stride
			wK.PutByte(byte(k))
			for r := 0; r < k; r++ {
				rows[2], txs[2] = append(rows[2], d[hl+r*g.stride:hl+(r+1)*g.stride]), append(txs[2], it.txIdx)
			}
			if g.tailLen > 0 {
				rows[3], txs[3] = append(rows[3], d[len(d)-g.tailLen:]), append(txs[3], it.txIdx)
			}
		}
		wSpec := NewByteWriter(32)
		wSpec.WriteUvarint(uint64(g.pg))
		wSpec.WriteBytesRaw(g.disc[:])
		for _, v := range [4]int{g.hdrLen, g.altHdrLen, g.tailLen, g.stride} {
			wSpec.WriteUvarint(uint64(v))
		}
		wSpec.PutByte(b2u8(hasAlt))
		var altBW []byte
		if hasAlt {
			altBW = wAltBW.Finish()
		}
		var tbls [4][]byte
		for t := 0; t < 4; t++ {
			tbls[t] = encodeLeanVecTable(rows[t], lens[t], txs[t], fast, txGIDSlab, txGIDOff)
		}
		packedGrps[gi] = PackSubStreams(wSpec.Buf, grpMasks[gi], altBW, wK.Buf, tbls[0], tbls[1], tbls[2], tbls[3])
	})
	wTop := NewByteWriter(len(groups) * 16)
	wTop.WriteUvarint(uint64(len(groups)))
	for _, pg := range packedGrps {
		wTop.WriteLenBytes(pg)
	}
	return handled, wTop.Buf
}

type rdVecDecGrp struct {
	disc                               [8]byte
	hdrLen, altHdrLen, tailLen, stride int
	hasAlt                             bool
	all                                []int
	isAlt                              []bool
	txs                                [4][]uint32
	relOff                             uint32
	subs                               [][]byte
}

type rdVecDecPlan struct {
	handled  []bool
	nHandled int
	grps     []rdVecDecGrp
	totBytes uint32
}

func planVecUnroll(blob []byte, refs []rdMainRef) (*rdVecDecPlan, error) {
	p := &rdVecDecPlan{handled: make([]bool, len(refs))}
	if len(blob) <= 1 {
		return p, nil
	}
	sTop := newBinScanner(blob)
	nGrp := int(sTop.uvarint())
	if sTop.err != nil || nGrp == 0 {
		return p, sTop.err
	}
	progKeys, progIdxs := groupRawByProg(len(refs), func(i int) uint32 { return rdProgInnerKey(refs[i].progGID, refs[i].parentRawIdx) })
	progByPG := make(map[uint32][]int, len(progKeys))
	for pr, pg := range progKeys {
		progByPG[pg] = progIdxs[pr]
	}
	p.grps = make([]rdVecDecGrp, nGrp)
	for gi := 0; gi < nGrp; gi++ {
		gb := sTop.bytes(int(sTop.uvarint()))
		if sTop.err != nil {
			return nil, sTop.err
		}
		subs, err := UnpackSubStreams(gb, 8)
		if err != nil {
			return nil, err
		}
		sSpec := newBinScanner(subs[0])
		pg := uint32(sSpec.uvarint())
		var disc [8]byte
		copy(disc[:], sSpec.bytes(8))
		hdrLen, altHdrLen, tailLen, stride := int(sSpec.uvarint()), int(sSpec.uvarint()), int(sSpec.uvarint()), int(sSpec.uvarint())
		hasAlt := sSpec.u8() != 0
		if sSpec.err != nil {
			return nil, sSpec.err
		}
		br := NewBitReader(subs[1])
		var all []int
		for _, idx := range progByPG[pg] {
			if !p.handled[idx] {
				b, err := br.ReadBit()
				if err != nil {
					return nil, err
				}
				if b == 1 {
					p.handled[idx], p.nHandled, all = true, p.nHandled+1, append(all, idx)
				}
			}
		}
		ks := subs[3]
		if len(ks) != len(all) {
			return nil, fmt.Errorf("solpack: vec k count mismatch")
		}
		g := &p.grps[gi]
		*g = rdVecDecGrp{disc: disc, hdrLen: hdrLen, altHdrLen: altHdrLen, tailLen: tailLen, stride: stride, hasAlt: hasAlt, all: all, relOff: p.totBytes, subs: subs}
		var brAlt *BitReader
		if hasAlt {
			g.isAlt, brAlt = make([]bool, len(all)), NewBitReader(subs[2])
		}
		for ai, idx := range all {
			txI, k, alt := refs[idx].txIdx, int(ks[ai]), false
			if hasAlt {
				b, err := brAlt.ReadBit()
				if err != nil {
					return nil, err
				}
				alt, g.isAlt[ai] = b == 1, b == 1
			}
			if alt {
				g.txs[1], p.totBytes = append(g.txs[1], txI), p.totBytes+uint32(8+altHdrLen+k*stride+tailLen)
			} else {
				g.txs[0], p.totBytes = append(g.txs[0], txI), p.totBytes+uint32(8+hdrLen+k*stride+tailLen)
			}
			for r := 0; r < k; r++ {
				g.txs[2] = append(g.txs[2], txI)
			}
			if tailLen > 0 {
				g.txs[3] = append(g.txs[3], txI)
			}
		}
	}
	return p, nil
}

func execVecUnroll(plan *rdVecDecPlan, vecBase uint32, refs []rdMainRef, out *DecodedArchive, txMap []uint32, globalPKs [][32]byte, workers int) error {
	if len(plan.grps) == 0 {
		return nil
	}
	var firstErr atomic.Pointer[error]
	rdRunParLPT(len(plan.grps), workers, func(gi int) int64 {
		return int64(len(plan.grps[gi].txs[2]))*int64(plan.grps[gi].stride) + int64(len(plan.grps[gi].all))
	}, func(_, gi int) {
		if firstErr.Load() != nil {
			return
		}
		g := &plan.grps[gi]
		lens := [4]int{g.hdrLen, g.altHdrLen, g.stride, g.tailLen}
		var slabs [4][]byte
		for t := 0; t < 4; t++ {
			sl, err := decodeLeanVecTable(g.subs[4+t], len(g.txs[t]), lens[t], g.txs[t], out, txMap, globalPKs)
			if err != nil {
				firstErr.CompareAndSwap(nil, &err)
				return
			}
			slabs[t] = sl
		}
		ks, pos, hi, ai2, ri, ti := g.subs[3], vecBase+g.relOff, 0, 0, 0, 0
		for idxI, origIdx := range g.all {
			k := int(ks[idxI])
			var hRow []byte
			if g.hasAlt && g.isAlt[idxI] {
				hRow, ai2 = slabs[1][ai2*g.altHdrLen:(ai2+1)*g.altHdrLen], ai2+1
			} else {
				hRow, hi = slabs[0][hi*g.hdrLen:(hi+1)*g.hdrLen], hi+1
			}
			sz := uint32(8 + len(hRow) + k*g.stride + g.tailLen)
			buf := out.RawBytes[pos : pos+sz]
			p := copy(buf, g.disc[:])
			p += copy(buf[p:], hRow)
			if k > 0 {
				p += copy(buf[p:], slabs[2][ri*g.stride:(ri+k)*g.stride])
				ri += k
			}
			if g.tailLen > 0 {
				copy(buf[p:], slabs[3][ti*g.tailLen:(ti+1)*g.tailLen])
				ti++
			}
			out.Instrs[refs[origIdx].insIdx].DataOff, out.Instrs[refs[origIdx].insIdx].DataLen, pos = pos, sz, pos+sz
		}
	})
	if ep := firstErr.Load(); ep != nil {
		return *ep
	}
	return nil
}

// =============================================================================
// 5. 32-THREAD PARALLEL CROSS-PROGRAM INTRA-TX SPAN DEDUP
// =============================================================================

func rdBuildTxCSR(n, numTxs int, txAt func(int) uint32) ([]uint32, []uint32) {
	off := make([]uint32, numTxs+1)
	for i := 0; i < n; i++ {
		off[txAt(i)+1]++
	}
	for t := 0; t < numTxs; t++ {
		off[t+1] += off[t]
	}
	flat, cur := make([]uint32, n), make([]uint32, numTxs)
	copy(cur, off[:numTxs])
	for i := 0; i < n; i++ {
		t := txAt(i)
		flat[cur[t]], cur[t] = uint32(i), cur[t]+1
	}
	return off, flat
}

func encodeIntraTxSpans(items []rdMainItem, numTxs, workers int) ([]rdMainItem, []byte) {
	n := len(items)
	if n < 2 || numTxs == 0 {
		return items, []byte{0}
	}
	txOff, txFlat := rdBuildTxCSR(n, numTxs, func(i int) uint32 { return items[i].txIdx })
	type refRec struct {
		itemIdx                  int
		progGID                  uint32
		srcRel, srcOff, matchLen uint32
		prefix, suffix           []byte
	}
	isRef := make([]bool, n)
	var mu sync.Mutex
	var refs []refRec
	runPar(numTxs, min(resolveWorkers(workers), numTxs), func(lo, hi int) {
		var out []refRec
		for txI := lo; txI < hi; txI++ {
			idxs := txFlat[txOff[txI]:txOff[txI+1]]
			for pos := 1; pos < len(idxs); pos++ {
				curIdx := int(idxs[pos])
				cur, d := &items[curIdx], items[curIdx].data
				if len(d) < 24 {
					continue
				}
				bestLen, bestSrcPos, bestSrcOff, bestDstOff := 0, 0, 0, 0
				for prevPos := pos - 1; prevPos >= 0 && bestLen < len(d)-16; prevPos-- {
					prev, pd := &items[idxs[prevPos]], items[idxs[prevPos]].data
					if prev.progGID == cur.progGID || len(pd) < 24 || len(pd) <= bestLen {
						continue
					}
					step := 16
					if len(d) > 256 {
						step = 24
					}
					for off := 0; off+16 <= len(d) && bestLen < len(d)-16; off += step {
						anc := d[off : off+16]
						if (binary.LittleEndian.Uint64(anc[:8]) | binary.LittleEndian.Uint64(anc[8:16])) == 0 {
							continue
						}
						for sPos := 0; sPos+16 <= len(pd); {
							rel := bytes.Index(pd[sPos:], anc)
							if rel < 0 {
								break
							}
							l, r, pl, pr := off, off+16, sPos+rel, sPos+rel+16
							for l > 0 && pl > 0 && d[l-1] == pd[pl-1] {
								l, pl = l-1, pl-1
							}
							for r < len(d) && pr < len(pd) && d[r] == pd[pr] {
								r, pr = r+1, pr+1
							}
							if r-l > bestLen {
								bestLen, bestSrcPos, bestSrcOff, bestDstOff = r-l, prevPos, pl, l
							}
							sPos = pr
							if r-l >= len(d)/2 {
								break
							}
						}
					}
				}
				if bestLen >= 24 && bestLen*100 >= len(d)*40 {
					isRef[curIdx], out = true, append(out, refRec{curIdx, cur.progGID, uint32(pos - bestSrcPos), uint32(bestSrcOff), uint32(bestLen), d[:bestDstOff], d[bestDstOff+bestLen:]})
				}
			}
		}
		if len(out) > 0 {
			mu.Lock()
			refs = append(refs, out...)
			mu.Unlock()
		}
	})
	if len(refs) == 0 {
		return items, []byte{0}
	}
	progHas := make(map[uint32]bool, 64)
	for i := range refs {
		progHas[refs[i].progGID] = true
	}
	progKeys, _ := groupRawByProg(n, func(i int) uint32 { return items[i].progGID })
	wProgMask, wItemMask := NewBitWriter(len(progKeys)/8+4), NewBitWriter(n/8+16)
	for _, pg := range progKeys {
		wProgMask.WriteBit(b2u8(progHas[pg]))
	}
	for i := 0; i < n; i++ {
		if progHas[items[i].progGID] {
			wItemMask.WriteBit(b2u8(isRef[i]))
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].progGID != refs[j].progGID {
			return refs[i].progGID < refs[j].progGID
		}
		return refs[i].itemIdx < refs[j].itemIdx
	})
	w := [7]ByteWriter{
		{Buf: make([]byte, 0, len(refs)*2)}, {Buf: make([]byte, 0, len(refs)*2)}, {Buf: make([]byte, 0, len(refs)*2)},
		{Buf: make([]byte, 0, len(refs))}, {Buf: make([]byte, 0, len(refs))}, {Buf: make([]byte, 0, len(refs)*4)}, {Buf: make([]byte, 0, len(refs)*4)},
	}
	for i := range refs {
		r := &refs[i]
		w[0].WriteUvarint(uint64(r.srcRel))
		w[1].WriteUvarint(uint64(r.srcOff))
		w[2].WriteUvarint(uint64(r.matchLen))
		w[3].WriteUvarint(uint64(len(r.prefix)))
		w[4].WriteUvarint(uint64(len(r.suffix)))
		w[5].WriteBytesRaw(r.prefix)
		w[6].WriteBytesRaw(r.suffix)
	}
	nonRefs := make([]rdMainItem, 0, n-len(refs))
	for i := range items {
		if !isRef[i] {
			nonRefs = append(nonRefs, items[i])
		}
	}
	return nonRefs, append([]byte{1}, PackSubStreams(wProgMask.Finish(), wItemMask.Finish(), w[0].Buf, w[1].Buf, w[2].Buf, w[3].Buf, w[4].Buf, w[5].Buf, w[6].Buf)...)
}

type rdSpanItem struct {
	srcRel, srcOff, matchLen, relOff uint32
	prefix, suffix                   []byte
}

type decodedSpanPlan struct {
	isRef    []bool
	items    []rdSpanItem
	slot     []uint32
	totBytes uint32
}

func parseIntraTxSpans(spanBlob []byte, refs []rdMainRef) (*decodedSpanPlan, error) {
	isRef := make([]bool, len(refs))
	if len(spanBlob) <= 1 || spanBlob[0] == 0 {
		return &decodedSpanPlan{isRef: isRef}, nil
	}
	subs, err := UnpackSubStreams(spanBlob[1:], 9)
	if err != nil {
		return nil, err
	}
	progKeys, _ := groupRawByProg(len(refs), func(i int) uint32 { return refs[i].progGID })
	progHas, brP := make(map[uint32]bool, 64), NewBitReader(subs[0])
	for _, pg := range progKeys {
		b, err := brP.ReadBit()
		if err != nil {
			return nil, err
		}
		if b == 1 {
			progHas[pg] = true
		}
	}
	brI := NewBitReader(subs[1])
	var order []int
	for i := range refs {
		if progHas[refs[i].progGID] {
			b, err := brI.ReadBit()
			if err != nil {
				return nil, err
			}
			if b == 1 {
				isRef[i], order = true, append(order, i)
			}
		}
	}
	if len(order) == 0 {
		return &decodedSpanPlan{isRef: isRef}, nil
	}
	sort.Slice(order, func(i, j int) bool {
		if pi, pj := refs[order[i]].progGID, refs[order[j]].progGID; pi != pj {
			return pi < pj
		}
		return order[i] < order[j]
	})
	var sc [7]binScanner
	for i := range sc {
		sc[i] = newBinScanner(subs[i+2])
	}
	spanItems, spanSlot, totBytes := make([]rdSpanItem, len(order)), make([]uint32, len(refs)), uint32(0)
	for oi, idx := range order {
		sr, so, ml := uint32(sc[0].uvarint()), uint32(sc[1].uvarint()), uint32(sc[2].uvarint())
		pl, sl := int(sc[3].uvarint()), int(sc[4].uvarint())
		pp, sp := sc[5].bytes(pl), sc[6].bytes(sl)
		if err := rdScannersErr(sc[:]); err != nil {
			return nil, err
		}
		spanItems[oi], spanSlot[idx], totBytes = rdSpanItem{sr, so, ml, totBytes, pp, sp}, uint32(oi+1), totBytes+uint32(pl)+ml+uint32(sl)
	}
	return &decodedSpanPlan{isRef, spanItems, spanSlot, totBytes}, nil
}

func execIntraTxSpans(plan *decodedSpanPlan, spanBase uint32, refs []rdMainRef, out *DecodedArchive, numTxs, workers int) error {
	if plan == nil || len(plan.items) == 0 {
		return nil
	}
	txOff, txFlat := rdBuildTxCSR(len(refs), numTxs, func(i int) uint32 { return refs[i].txIdx })
	var firstErr atomic.Pointer[error]
	runPar(numTxs, workers, func(lo, hi int) {
		for txI := lo; txI < hi && firstErr.Load() == nil; txI++ {
			idxs := txFlat[txOff[txI]:txOff[txI+1]]
			for pos := 0; pos < len(idxs); pos++ {
				curIdx := int(idxs[pos])
				slot := plan.slot[curIdx]
				if slot == 0 {
					continue
				}
				sp := &plan.items[slot-1]
				if int(sp.srcRel) == 0 || int(sp.srcRel) > pos {
					err := fmt.Errorf("solpack: span srcRel out of range")
					firstErr.CompareAndSwap(nil, &err)
					return
				}
				srcIns := &out.Instrs[refs[idxs[pos-int(sp.srcRel)]].insIdx]
				srcData := out.RawBytes[srcIns.DataOff : srcIns.DataOff+srcIns.DataLen]
				if int(sp.srcOff)+int(sp.matchLen) > len(srcData) {
					err := fmt.Errorf("solpack: span slice out of range")
					firstErr.CompareAndSwap(nil, &err)
					return
				}
				outOff, sz := spanBase+sp.relOff, uint32(len(sp.prefix))+sp.matchLen+uint32(len(sp.suffix))
				dst := out.RawBytes[outOff : outOff+sz]
				p := copy(dst, sp.prefix)
				p += copy(dst[p:], srcData[sp.srcOff:sp.srcOff+sp.matchLen])
				copy(dst[p:], sp.suffix)
				out.Instrs[refs[curIdx].insIdx].DataOff, out.Instrs[refs[curIdx].insIdx].DataLen = outOff, sz
			}
		}
	})
	if ep := firstErr.Load(); ep != nil {
		return *ep
	}
	return nil
}

// =============================================================================
// 6. CORE MAIN: KEYSORT + 7-OP UNIFIED GREEDY SMARTFIELDS + CONST/ROWXOR-BT
// =============================================================================

type rdDiscKey struct {
	dLen uint8
	d    [16]byte
}

func getDiscKey(d []byte, forceLen int) rdDiscKey {
	var k rdDiscKey
	l := len(d)
	switch {
	case forceLen > 0:
		l = min(l, forceLen)
	case isAnchorEmitCPI(d):
		l = 16
	case l >= 8:
		l = 8
	}
	k.dLen = uint8(l)
	copy(k.d[:], d[:l])
	return k
}

const (
	sfOpRaw            uint8 = 0
	sfOpAcctDelta      uint8 = 1 // p1: 0..15=ixAcc, 16..31=parAcc, 32..39=pkCol; p2=kind(0..5)
	sfOpTxAllPool      uint8 = 2 // tag(255=0, 1..254=pool, 0=miss)
	sfOpKeyedDelta     uint8 = 3 // p1: 0..3=pk, 4..11=ixAcc, 12..19=parAcc, 20=feePayer
	sfOpMulDiv10kCeil  uint8 = 4 // p1=colA, p2=colB ceil(A*B/10000)
	sfOpMulDiv10kFloor uint8 = 5 // p1=colA, p2=colB floor(A*B/10000)
	sfOpBpsDown        uint8 = 6 // p1: 0..15=ixAcc, 16..31=parAcc, 32..39=pkCol
	sfOpBpsUp          uint8 = 7 // p1: 0..15=ixAcc, 16..31=parAcc, 32..39=pkCol (+InvBps)
)

var sfOpNParams = [8]uint8{0, 2, 0, 1, 2, 2, 1, 1}

func sfIsTagOp(op uint8) bool { return op == sfOpTxAllPool || op == sfOpBpsDown || op == sfOpBpsUp }

func rdSlotAccIdx(p1 uint8, origR int, rawIdx, parentRawIdx int, rawAccs RawAccCSR, pkTxAccIdx [][]int16) int {
	if p1 < 16 {
		return rdAccIdx(rawAccs.Slice(rawIdx), int(p1))
	}
	if p1 < 32 {
		if parentRawIdx >= 0 {
			return rdAccIdx(rawAccs.Slice(parentRawIdx), int(p1-16))
		}
		return -1
	}
	return int(pkTxAccIdx[p1-32][origR])
}

func rdKeyAccIdx(src uint8, rawIdx, parentRawIdx int, rawAccs RawAccCSR) int {
	if src < 12 {
		return rdAccIdx(rawAccs.Slice(rawIdx), int(src-4))
	}
	if src < 20 {
		if parentRawIdx >= 0 {
			return rdAccIdx(rawAccs.Slice(parentRawIdx), int(src-12))
		}
		return -1
	}
	return 0
}

func rdEncKeyVal(src uint8, origR int, it *rdMainItem, pkColGIDs [][]uint32, rawAccs RawAccCSR, txGIDSlab, txGIDOff []uint32) uint32 {
	if src < 4 {
		if int(src) < len(pkColGIDs) && pkColGIDs[src][origR] < 0x80000000 {
			return pkColGIDs[src][origR]
		}
		return InvalidGID
	}
	if ai := rdKeyAccIdx(src, it.rawIdx, it.parentRawIdx, rawAccs); ai >= 0 {
		if lo, hi := txGIDOff[it.txIdx], txGIDOff[it.txIdx+1]; uint32(ai) < hi-lo {
			return txGIDSlab[lo+uint32(ai)]
		}
	}
	return InvalidGID
}

func rdDecKeyVal(src uint8, origR int, ref *rdMainRef, pkColGIDs [][]uint32, rawAccs RawAccCSR, out *DecodedArchive, txMap []uint32) uint32 {
	if src < 4 {
		if int(src) < len(pkColGIDs) && pkColGIDs[src][origR] < 0x80000000 {
			return pkColGIDs[src][origR]
		}
		return InvalidGID
	}
	if ai := rdKeyAccIdx(src, ref.rawIdx, ref.parentRawIdx, rawAccs); ai >= 0 {
		if tx := &out.Txs[txMap[ref.txIdx]]; ai < int(tx.AKCount) {
			return out.AKs[tx.AKStart+uint32(ai)].PK
		}
	}
	return InvalidGID
}

// rdFillDecKeys fills ks[0..len(idxs)-1] with sort keys, hoisting the src switch outside the row loop.
func rdFillDecKeys(ks []uint32, src uint8, idxs []int, refs []rdMainRef, pkColGIDs [][]uint32, rawAccs RawAccCSR, out *DecodedArchive, txMap []uint32) {
	txs, aks := out.Txs, out.AKs
	if src < 4 {
		var col []uint32
		if int(src) < len(pkColGIDs) {
			col = pkColGIDs[src]
		}
		for r := range idxs {
			ks[r] = InvalidGID
			if col != nil && col[r] < 0x80000000 {
				ks[r] = col[r]
			}
		}
		return
	}
	if src == 20 {
		for r, idx := range idxs {
			ks[r] = InvalidGID
			if tx := &txs[txMap[refs[idx].txIdx]]; tx.AKCount > 0 {
				ks[r] = aks[tx.AKStart].PK
			}
		}
		return
	}
	isPar, slot := src >= 12, int(src-4)
	if isPar {
		slot -= 8
	}
	for r, idx := range idxs {
		ref, g := &refs[idx], InvalidGID
		accIdx := ref.rawIdx
		if isPar {
			accIdx = ref.parentRawIdx
		}
		if accIdx >= 0 {
			if ai := rdAccIdx(rawAccs.Slice(accIdx), slot); ai >= 0 {
				if tx := &txs[txMap[ref.txIdx]]; ai < int(tx.AKCount) {
					g = aks[tx.AKStart+uint32(ai)].PK
				}
			}
		}
		ks[r] = g
	}
}

type rdEncScratch struct {
	w         [8]ByteWriter
	bodySlab  []byte
	bodyRows  [][]byte
	ord       []int
	radTmp    []int
	ks        []uint32
	pkGIDSlab []uint32
	pkAccSlab []int16
	valsSlab  []uint64
	res       []uint64
	tags      []byte
	misses    []uint64
	prevRow   map[uint32]int
	lastMap   map[uint32]uint64
	lastU64   map[uint32]uint64
	poolCache rdMetaPoolCache
	sampPools []uint64
	sampPOff  [513]uint32
}

func newRDEncScratch() rdEncScratch {
	s := rdEncScratch{prevRow: make(map[uint32]int, 128), lastMap: make(map[uint32]uint64, 128), lastU64: make(map[uint32]uint64, 128)}
	s.poolCache.init()
	return s
}

func encodeCoreBody(
	ws *rdEncScratch, bodyRows [][]byte, remBodyLen int, idxs []int, items []rdMainItem,
	pkColGIDs [][]uint32, pkTxAccIdx [][]int16, rawAccs RawAccCSR,
	txGIDSlab, txGIDOff []uint32, txSrc *rdTxSource,
) {
	wMeta, wVar, wPay, nRows := &ws.w[5], &ws.w[6], &ws.w[7], len(bodyRows)
	if nRows < 16 || remBodyLen < 4 {
		wMeta.PutByte(0)
		for _, row := range bodyRows {
			wPay.WriteBytesRaw(row)
		}
		return
	}

	isConst, uniqB := rdAnalyzeCols(bodyRows, remBodyLen)
	sortKey := byte(0)
	if nRows >= 32 {
		sN := min(nRows, 256)
		var varCols []int
		for c := 0; c < remBodyLen; c++ {
			if !isConst[c] {
				varCols = append(varCols, c)
			}
		}
		if len(varCols) > 0 {
			prevRow, bestScore := ws.prevRow, 0
			trySK := func(src uint8) {
				clear(prevRow)
				matches, pairs := 0, 0
				for r := 0; r < sN; r++ {
					k := rdEncKeyVal(src, r, &items[idxs[r]], pkColGIDs, rawAccs, txGIDSlab, txGIDOff)
					if k == InvalidGID {
						continue
					}
					if pr, ok := prevRow[k]; ok {
						pairs++
						a, b := bodyRows[pr], bodyRows[r]
						for _, c := range varCols {
							if a[c] == b[c] {
								matches++
							}
						}
					}
					prevRow[k] = r
				}
				if len(prevRow) >= 2 && pairs*4 >= sN && matches > bestScore {
					bestScore, sortKey = matches, src+1
				}
			}
			for s := uint8(0); s < uint8(min(len(pkColGIDs), 4)); s++ {
				trySK(s)
			}
			for s := uint8(0); s < 8; s++ {
				trySK(4 + s)
				trySK(12 + s)
			}
			trySK(20)
		}
	}
	ws.ord = rdFillOrd(ws.ord, nRows)
	if sortKey != 0 && nRows >= 32 {
		ws.ks, ws.radTmp = slices.Grow(ws.ks[:0], nRows)[:nRows], slices.Grow(ws.radTmp[:0], nRows)[:nRows]
		for r := 0; r < nRows; r++ {
			ws.ks[r] = rdEncKeyVal(sortKey-1, r, &items[idxs[r]], pkColGIDs, rawAccs, txGIDSlab, txGIDOff)
		}
		rdRadixSortU32(ws.ord, ws.radTmp, ws.ks)
	}
	ord := ws.ord

	used := make([]bool, remBodyLen)
	type colPlan struct {
		off, valStart, bits int
		op, p1, p2          uint8
		maxSmall            bool
	}
	var planned []colPlan
	ws.valsSlab = ws.valsSlab[:0]

	if nRows >= 16 && remBodyLen >= 8 {
		samp, samp32 := rdStratSample(nRows, 512), rdStrideSample(nRows, 32)
		sampleN, s32, bestAlign := len(samp), len(samp32), 0
		if remBodyLen >= 9 {
			bestSc := -1
			for al := 0; al < 8 && al+8 <= remBodyLen; al++ {
				sc := 0
				for off := al; off+8 <= remBodyLen; off += 8 {
					if uniqB[off] >= 16 && uniqB[off+7] <= 4 {
						sc += 2
					} else if uniqB[off] > uniqB[off+7]*2 {
						sc++
					}
				}
				if sc > bestSc {
					bestSc, bestAlign = sc, al
				}
			}
		}

		type s32Slot struct {
			ready bool
			hasK  uint8
			vals  [6][32]uint64
			ok    [6][32]bool
		}
		var slotCache [36]s32Slot
		var sampTx [512]uint32
		minAccLen, minParLen := len(rawAccs.Slice(items[idxs[ord[samp[0]]]].rawIdx)), 0
		if p0 := items[idxs[ord[samp[0]]]].parentRawIdx; p0 >= 0 {
			minParLen = len(rawAccs.Slice(p0))
		}
		for si, ri := range samp {
			it := &items[idxs[ord[ri]]]
			sampTx[si] = it.txIdx
			if si > 0 {
				minAccLen = min(minAccLen, len(rawAccs.Slice(it.rawIdx)))
				if it.parentRawIdx < 0 {
					minParLen = 0
				} else {
					minParLen = min(minParLen, len(rawAccs.Slice(it.parentRawIdx)))
				}
			}
		}

		var denseKey [21][512]uint16
		var denseReady, denseSkip [21]bool
		var seenGen [512]uint16
		var lastVal [512]uint64
		var curGen uint16
		var sampAI [36][512]int16
		var sampAIReady [36]bool
		sampPoolsBuilt := false

		var candOffs []int
		for off := bestAlign; off+8 <= remBodyLen; {
			if (isConst[off] || uniqB[off] <= 2) && off+9 <= remBodyLen && !isConst[off+1] && uniqB[off+1] >= 4 && uniqB[off+8] <= 4 {
				off++
				continue
			}
			candOffs, off = append(candOffs, off), off+8
		}

		for _, off := range candOffs {
			if slices.Contains(used[off:off+8], true) {
				continue
			}
			valStart := len(ws.valsSlab)
			ws.valsSlab = slices.Grow(ws.valsSlab, nRows)[:valStart+nRows]
			vals := ws.valsSlab[valStart : valStart+nRows]
			allEq := true
			for ri, origR := range ord {
				vals[ri] = binary.LittleEndian.Uint64(bodyRows[origR][off : off+8])
				if ri > 0 && vals[ri] != vals[0] {
					allEq = false
				}
			}
			if allEq {
				ws.valsSlab = ws.valsSlab[:valStart]
				continue
			}
			rawB, smallBps := 0, true
			for _, ri := range samp {
				rawB += u64BitCost(vals[ri])
				if vals[ri] >= 10000 {
					smallBps = false
				}
			}
			bestOp, bestP1, bestP2, bestB := sfOpRaw, uint8(0), uint8(0), rawB

			// 1. Unified POD Account State + BpsDown/Up(+InvBps)
			testAcct := func(base, nSlots int, getAI func(slot, ri int) int, p1Off uint8) {
				for slot := 0; slot < nSlots && bestB*88 > sampleN*100; slot++ {
					ci := base + slot
					sl := &slotCache[ci]
					if !sl.ready {
						sl.ready = true
						for si, ri := range samp32 {
							vs, m := txSrc.at(items[idxs[ord[ri]]].txIdx).acctAll6(getAI(slot, ri))
							sl.hasK |= m
							for k := 0; k < 6; k++ {
								sl.vals[k][si], sl.ok[k][si] = vs[k], (m&(1<<uint(k))) != 0
							}
						}
					}
					if sl.hasK == 0 {
						continue
					}
					ensureAI := func() *[512]int16 {
						if !sampAIReady[ci] {
							sampAIReady[ci] = true
							for si, ri := range samp {
								sampAI[ci][si] = int16(getAI(slot, ri))
							}
						}
						return &sampAI[ci]
					}
					for kind := uint8(0); kind < 6 && bestB*88 > sampleN*100; kind++ {
						if sl.hasK&(1<<kind) == 0 {
							continue
						}
						near, kv, ko := 0, &sl.vals[kind], &sl.ok[kind]
						for si, ri := range samp32 {
							if ko[si] && absDiffU64(vals[ri], kv[si]) <= (vals[ri]>>2)+16 {
								near++
							}
						}
						if near*6 < s32 {
							continue
						}
						ais, dB, lim := ensureAI(), 0, (bestB*88+99)/100
						for si, ri := range samp {
							pv, _ := txSrc.at(sampTx[si]).acctVal(int(ais[si]), kind)
							if dB += u64BitCost(ZigZagEncode(int64(vals[ri] - pv))); dB+(sampleN-1-si) >= lim {
								dB = lim
								break
							}
						}
						if dB*100 < bestB*88 {
							bestB, bestOp, bestP1, bestP2 = dB, sfOpAcctDelta, p1Off+uint8(slot), kind
						}
					}
					if bestB*88 <= sampleN*400 {
						continue
					}
					nearDn, nearUp := 0, 0
					for si, ri := range samp32 {
						v := vals[ri]
						if v <= 1 {
							continue
						}
						if v == ^uint64(0) {
							nearUp++
							continue
						}
						var ref uint64
						if sl.ok[2][si] && sl.vals[2][si] > 0 {
							ref = sl.vals[2][si]
						} else if sl.ok[5][si] {
							ref = sl.vals[5][si]
						}
						if ref != 0 {
							if v <= ref && v*2 >= ref {
								nearDn++
							} else if v >= ref && v <= ref*2 {
								nearUp++
							}
						}
					}
					for _, isUp := range [2]bool{false, true} {
						if (!isUp && nearDn*5 < s32) || (isUp && nearUp*5 < s32) {
							continue
						}
						ais, bB, lim := ensureAI(), 0, (bestB*88+99)/100
						for si, ri := range samp {
							if v := vals[ri]; v <= 1 || (isUp && v == ^uint64(0)) {
								bB += 4
							} else if ref, _ := txSrc.at(sampTx[si]).acctAbsDOrBal(int(ais[si])); true {
								if bi, ba, bs := rdBestBps(v, ref, isUp); bi >= 0 && ba < v/4 {
									bB += 5 + u64BitCost(ZigZagEncode(bs))
								} else {
									bB += 5 + u64BitCost(v)
								}
							}
							if bB+(sampleN-1-si)*4 >= lim {
								bB = lim
								break
							}
						}
						if bB*100 < bestB*88 {
							bop := sfOpBpsDown
							if isUp {
								bop = sfOpBpsUp
							}
							bestB, bestOp, bestP1, bestP2 = bB, bop, p1Off+uint8(slot), 0
						}
					}
				}
			}
			testAcct(0, min(len(pkTxAccIdx), 8), func(s, ri int) int { return int(pkTxAccIdx[s][ord[ri]]) }, 32)
			if minAccLen > 0 {
				testAcct(8, min(minAccLen, 16), func(s, ri int) int { return rdAccIdx(rawAccs.Slice(items[idxs[ord[ri]]].rawIdx), s) }, 0)
			}
			if minParLen > 0 {
				testAcct(24, min(minParLen, 12), func(s, ri int) int { return rdAccIdx(rawAccs.Slice(items[idxs[ord[ri]]].parentRawIdx), s) }, 16)
			}

			// 2. TxAllPool
			if bestB*88 > sampleN*400 {
				if !sampPoolsBuilt {
					sampPoolsBuilt, ws.sampPools, ws.sampPOff[0] = true, ws.sampPools[:0], 0
					for si := 0; si < sampleN; si++ {
						ws.sampPools = append(ws.sampPools, ws.poolCache.getFull(txSrc, sampTx[si])...)
						ws.sampPOff[si+1] = uint32(len(ws.sampPools))
					}
				}
				uB, hits, lim := 0, 0, (bestB*88+99)/100
				for si, ri := range samp {
					if v := vals[ri]; v == 0 {
						hits, uB = hits+1, uB+4
					} else if slices.Contains(ws.sampPools[ws.sampPOff[si]:ws.sampPOff[si+1]], v) {
						hits, uB = hits+1, uB+5
					} else {
						uB += 5 + u64BitCost(v)
					}
					if uB+(sampleN-1-si)*4 >= lim {
						uB = lim
						break
					}
				}
				if hits*4 >= sampleN && uB*100 < bestB*88 {
					bestB, bestOp, bestP1, bestP2 = uB, sfOpTxAllPool, 0, 0
				}
			}

			// 3. KeyedDelta (24-bit capped)
			for src := uint8(0); src <= 20 && bestB*86 > sampleN*100; src++ {
				if (src < 4 && int(src) >= len(pkColGIDs)) || (src >= 4 && src < 12 && int(src-4) >= minAccLen) || (src >= 12 && src < 20 && int(src-12) >= minParLen) {
					continue
				}
				if !denseReady[src] {
					denseReady[src] = true
					clear(ws.lastMap)
					nxt := uint16(0)
					for si, ri := range samp {
						origR := ord[ri]
						k := rdEncKeyVal(src, origR, &items[idxs[origR]], pkColGIDs, rawAccs, txGIDSlab, txGIDOff)
						if id, ok := ws.lastMap[k]; ok {
							denseKey[src][si] = uint16(id)
						} else {
							ws.lastMap[k], denseKey[src][si], nxt = uint64(nxt), nxt, nxt+1
						}
					}
					denseSkip[src] = int(nxt) >= sampleN-4
				}
				if denseSkip[src] {
					continue
				}
				if curGen++; curGen == 0 {
					clear(seenGen[:])
					curGen = 1
				}
				dk, g, kB, lim := denseKey[src][:sampleN], curGen, 0, min((bestB*86+99)/100, sampleN*24+1)
				for si, ri := range samp {
					id, v := dk[si], vals[ri]
					if seenGen[id] == g {
						kB += u64BitCost(ZigZagEncode(int64(v - lastVal[id])))
					} else {
						seenGen[id], kB = g, kB+u64BitCost(v)
					}
					lastVal[id] = v
					if kB+(sampleN-1-si) >= lim {
						kB = lim
						break
					}
				}
				if kB*100 < bestB*86 && kB <= sampleN*24 {
					bestB, bestOp, bestP1, bestP2 = kB, sfOpKeyedDelta, src, 0
				}
			}

			nonConst := 0
			for p := off; p < off+8; p++ {
				if !isConst[p] {
					nonConst++
				}
			}
			if (bestOp != sfOpRaw || bestB <= sampleN*24 || (nonConst <= 4 && bestB*100 < nonConst*8*sampleN*85)) && len(planned) < 250 {
				planned = append(planned, colPlan{off, valStart, bestB, bestOp, bestP1, bestP2, smallBps})
				for p := off; p < off+8; p++ {
					used[p] = true
				}
			} else {
				ws.valsSlab = ws.valsSlab[:valStart]
			}
		}

		// Pass 2: MulDiv10kCeil/Floor
		for i := 1; i < len(planned); i++ {
			c := &planned[i]
			if c.bits <= sampleN*5 {
				continue
			}
			cv, curB := ws.valsSlab[c.valStart:c.valStart+nRows], c.bits
			for a := 0; a < i; a++ {
				if planned[a].maxSmall {
					continue
				}
				av := ws.valsSlab[planned[a].valStart : planned[a].valStart+nRows]
				for b := 0; b < i; b++ {
					if a == b || !planned[b].maxSmall {
						continue
					}
					bv := ws.valsSlab[planned[b].valStart : planned[b].valStart+nRows]
					for _, isC := range [2]bool{true, false} {
						nNear := 0
						for _, ri := range samp32 {
							if v := cv[ri]; absDiffU64(v, rdMulDiv10k(av[ri], bv[ri], isC)) <= (v>>4)+16 {
								nNear++
							}
						}
						if nNear*3 < s32 {
							continue
						}
						dB, lim := 0, (curB*85+99)/100
						for si, ri := range samp {
							if dB += u64BitCost(ZigZagEncode(int64(cv[ri] - rdMulDiv10k(av[ri], bv[ri], isC)))); dB+(sampleN-1-si) >= lim {
								dB = lim
								break
							}
						}
						if dB*100 < curB*85 {
							op := sfOpMulDiv10kFloor
							if isC {
								op = sfOpMulDiv10kCeil
							}
							curB, c.bits, c.op, c.p1, c.p2 = dB, dB, op, uint8(a), uint8(b)
						}
					}
				}
			}
		}
	}

	if sortKey != 0 {
		wMeta.PutByte(1 | 0x80)
		wMeta.PutByte(sortKey)
	} else {
		wMeta.PutByte(1)
	}
	wMeta.WriteUvarint(uint64(len(planned)))
	for i := range planned {
		c := &planned[i]
		wMeta.WriteUvarint(uint64(c.off))
		wMeta.PutByte(c.op)
		if sfOpNParams[c.op] >= 1 {
			wMeta.PutByte(c.p1)
		}
		if sfOpNParams[c.op] >= 2 {
			wMeta.PutByte(c.p2)
		}
	}

	ws.res = slices.Grow(ws.res[:0], nRows)[:nRows]
	res, lastU64 := ws.res, ws.lastU64
	for i := range planned {
		c, cv := &planned[i], ws.valsSlab[planned[i].valStart:planned[i].valStart+nRows]
		if sfIsTagOp(c.op) {
			ws.tags = slices.Grow(ws.tags[:0], nRows)[:nRows]
			tags, misses := ws.tags, ws.misses[:0]
			if c.op == sfOpTxAllPool {
				for ri, origR := range ord {
					if v := cv[ri]; v == 0 {
						tags[ri] = 255
					} else if t := ws.poolCache.findVal(txSrc, items[idxs[origR]].txIdx, v); t != 0 {
						tags[ri] = t
					} else {
						tags[ri], misses = 0, append(misses, v)
					}
				}
			} else {
				p1, isUp := c.p1, c.op == sfOpBpsUp
				for ri, origR := range ord {
					switch v := cv[ri]; {
					case v == 0:
						tags[ri] = 254
					case v == 1:
						tags[ri] = 255
					case isUp && v == ^uint64(0):
						tags[ri] = 253
					default:
						it := &items[idxs[origR]]
						ref, _ := txSrc.at(it.txIdx).acctAbsDOrBal(rdSlotAccIdx(p1, origR, it.rawIdx, it.parentRawIdx, rawAccs, pkTxAccIdx))
						if bi, ba, bs := rdBestBps(v, ref, isUp); bi >= 0 && ba < v/4 {
							tags[ri], misses = byte(bi+1), append(misses, ZigZagEncode(bs))
						} else {
							tags[ri], misses = 0, append(misses, v)
						}
					}
				}
			}
			ws.misses = misses
			allEq := true
			for _, t := range tags[1:] {
				if t != tags[0] {
					allEq = false
					break
				}
			}
			wMeta.PutByte(b2u8(allEq))
			if allEq {
				wMeta.PutByte(tags[0])
			} else {
				wPay.WriteBytesRaw(tags)
			}
			for _, mv := range misses {
				wVar.WriteUvarint(mv)
			}
			continue
		}
		switch c.op {
		case sfOpRaw:
			copy(res, cv)
		case sfOpAcctDelta:
			for ri, origR := range ord {
				it := &items[idxs[origR]]
				pv, _ := txSrc.at(it.txIdx).acctVal(rdSlotAccIdx(c.p1, origR, it.rawIdx, it.parentRawIdx, rawAccs, pkTxAccIdx), c.p2)
				res[ri] = ZigZagEncode(int64(cv[ri] - pv))
			}
		case sfOpKeyedDelta:
			clear(lastU64)
			reuseSortK := sortKey != 0 && nRows >= 32 && c.p1 == sortKey-1
			for ri, origR := range ord {
				var k uint32
				if reuseSortK {
					k = ws.ks[origR]
				} else {
					k = rdEncKeyVal(c.p1, origR, &items[idxs[origR]], pkColGIDs, rawAccs, txGIDSlab, txGIDOff)
				}
				if prev, ok := lastU64[k]; ok {
					res[ri] = ZigZagEncode(int64(cv[ri] - prev))
				} else {
					res[ri] = cv[ri]
				}
				lastU64[k] = cv[ri]
			}
		case sfOpMulDiv10kCeil, sfOpMulDiv10kFloor:
			av, bv, ceil := ws.valsSlab[planned[c.p1].valStart:planned[c.p1].valStart+nRows], ws.valsSlab[planned[c.p2].valStart:planned[c.p2].valStart+nRows], c.op == sfOpMulDiv10kCeil
			for ri := 0; ri < nRows; ri++ {
				res[ri] = ZigZagEncode(int64(cv[ri] - rdMulDiv10k(av[ri], bv[ri], ceil)))
			}
		}
		rdWriteColRes(wMeta, wVar, wPay, res)
	}
	var sortKS []uint32
	if sortKey != 0 && nRows >= 32 {
		sortKS = ws.ks
	}
	rdEmitConstAndRem(wMeta, wPay, bodyRows, remBodyLen, used, isConst, ord, sortKS)
}

// =============================================================================
// 7. TOP-LEVEL ENCODER (EncodeRawInstrData / EncodeRawInstrDataWithIndex)
// =============================================================================

func rdScanCorePKOffs(items []rdMainItem, idxs []int, stripLen, remL int, fast *fastPKLookup) []int {
	if len(idxs) < 2 || remL < 32 {
		return nil
	}
	step, nRows := max(1, len(idxs)/256), len(idxs)
	sample := make([]int, 0, min(nRows, 257))
	for i := 0; i < nRows; i += step {
		sample = append(sample, idxs[i])
	}
	ns := len(sample)
	type cand struct{ off, score int }
	var cands []cand
	for off := 0; off <= remL-32; off++ {
		nz, z := 0, 0
		for _, rIdx := range sample {
			if _, kind := fast.classify32(items[rIdx].data[stripLen+off : stripLen+off+32]); kind == 2 {
				nz++
			} else if kind == 1 {
				z++
			}
		}
		if nz*20 >= ns || (nz >= 3 && (nz+z)*4 >= ns) {
			cands = append(cands, cand{off, 10*nz + z})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].off < cands[j].off
	})
	used := make([]bool, remL)
	var pkOffs []int
	for _, c := range cands {
		if !slices.Contains(used[c.off:c.off+32], true) {
			for p := c.off; p < c.off+32; p++ {
				used[p] = true
			}
			pkOffs = append(pkOffs, c.off)
		}
	}
	slices.Sort(pkOffs)
	return pkOffs
}

func EncodeRawInstrData(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, workers int) []byte {
	return EncodeRawInstrDataWithIndex(arenas, l2g, d, nil, workers)
}

func EncodeRawInstrDataWithIndex(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, idx *RawAccArenaIndex, workers int) []byte {
	workers = resolveWorkers(workers)
	if idx == nil {
		idx = BuildRawAccArenaIndex(arenas, l2g, d)
	}
	cbBlob, mainItems := encodeCB2(idx.cbItems), idx.mainItems
	if len(mainItems) == 0 {
		return PackSubStreams(cbBlob, nil, idx.fallback, nil)
	}

	txGIDSlab, txGIDOff, rawAccs := idx.txGIDSlab, idx.txGIDOff, idx.accCSR
	txSrc, fast := rdTxSource{arenas: arenas, txLocs: idx.txLocs}, newFastPKLookup(d.Pubkeys)
	vecHandled, vecBlob := encodeVecUnroll(mainItems, fast, txGIDSlab, txGIDOff, workers)
	afterVec := make([]rdMainItem, 0, len(mainItems))
	for i := range mainItems {
		if !vecHandled[i] {
			afterVec = append(afterVec, mainItems[i])
		}
	}
	items, spanBlob := encodeIntraTxSpans(afterVec, len(idx.txLocs), workers)

	_, progIdxs := groupRawByProg(len(items), func(i int) uint32 { return rdProgInnerKey(items[i].progGID, items[i].parentRawIdx) })
	lenW := NewByteWriter(len(items) * 2)
	plBuckets := rdGroupByLen(progIdxs, func(i int) int {
		l := len(items[i].data)
		lenW.WriteUvarint(uint64(l))
		return l
	})

	type subBkt struct {
		origLen, stripLen int
		idxs              []int
	}
	type discPlan struct {
		hot      []rdDiscKey
		parts    [][]int
		routes   []byte
		hasResid bool
	}
	dPlans := make([]discPlan, len(plBuckets))
	rdRunParLPT(len(plBuckets), min(workers, max(1, len(plBuckets))), func(i int) int64 { return int64(len(plBuckets[i].idxs)) }, func(_, pi int) {
		idxs, l := plBuckets[pi].idxs, plBuckets[pi].l
		if l == 0 || len(idxs) < 16 {
			return
		}
		forceLen, mask64 := 0, uint64(0)
		var bestF map[uint64]int
		if l >= 8 && !isAnchorEmitCPI(items[idxs[0]].data) {
			for _, tryL := range [4]int{8, 4, 2, 1} {
				m, f := ^uint64(0)>>(64-uint(tryL)*8), make(map[uint64]int, 32)
				for _, ri := range idxs {
					f[binary.LittleEndian.Uint64(items[ri].data[:8])&m]++
				}
				cov, nH := 0, 0
				for _, c := range f {
					if c >= 16 {
						cov, nH = cov+c, nH+1
					}
				}
				if cov*10 >= len(idxs)*8 && nH <= 32 {
					forceLen, mask64, bestF = tryL, m, f
					break
				}
			}
		}
		var hot []rdDiscKey
		freq := make(map[rdDiscKey]int, 32)
		if bestF != nil {
			for k64, c := range bestF {
				if c >= 16 {
					var dk rdDiscKey
					var buf [8]byte
					binary.LittleEndian.PutUint64(buf[:], k64)
					dk.dLen = uint8(forceLen)
					copy(dk.d[:forceLen], buf[:forceLen])
					hot, freq[dk] = append(hot, dk), c
				}
			}
		} else {
			for _, ri := range idxs {
				freq[getDiscKey(items[ri].data, forceLen)]++
			}
			for dk, c := range freq {
				if c >= 16 {
					hot = append(hot, dk)
				}
			}
		}
		if len(hot) == 0 {
			return
		}
		sort.Slice(hot, func(i, j int) bool {
			if freq[hot[i]] != freq[hot[j]] {
				return freq[hot[i]] > freq[hot[j]]
			}
			return bytes.Compare(hot[i].d[:hot[i].dLen], hot[j].d[:hot[j].dLen]) < 0
		})
		parts := make([][]int, len(hot)+1)
		var sidAt func(d []byte) int
		if bestF != nil {
			hotID64 := make(map[uint64]int, len(hot))
			for i, dk := range hot {
				hotID64[binary.LittleEndian.Uint64(dk.d[:8])&mask64] = i + 1
			}
			sidAt = func(d []byte) int { return hotID64[binary.LittleEndian.Uint64(d[:8])&mask64] }
		} else {
			hotID := make(map[rdDiscKey]int, len(hot))
			for i, dk := range hot {
				hotID[dk] = i + 1
			}
			sidAt = func(d []byte) int { return hotID[getDiscKey(d, forceLen)] }
		}
		for _, ri := range idxs {
			sid := sidAt(items[ri].data)
			parts[sid] = append(parts[sid], ri)
		}
		hasResid := len(parts[0]) > 0
		var routes []byte
		if len(hot)+int(b2u8(hasResid)) > 1 {
			rw := NewByteWriter(len(idxs))
			for _, ri := range idxs {
				sid := sidAt(items[ri].data)
				if !hasResid {
					sid--
				}
				rw.WriteUvarint(uint64(sid))
			}
			routes = rw.Buf
		}
		dPlans[pi] = discPlan{hot, parts, routes, hasResid}
	})

	discMeta, routeW := NewByteWriter(4096), NewByteWriter(len(items))
	var subs []subBkt
	for pi, pb := range plBuckets {
		dp := &dPlans[pi]
		if len(dp.hot) == 0 {
			discMeta.WriteUvarint(0)
			subs = append(subs, subBkt{pb.l, 0, pb.idxs})
			continue
		}
		discMeta.WriteUvarint((uint64(len(dp.hot)) << 1) | uint64(b2u8(dp.hasResid)))
		for _, dk := range dp.hot {
			discMeta.PutByte(dk.dLen)
			discMeta.WriteBytesRaw(dk.d[:dk.dLen])
		}
		routeW.WriteBytesRaw(dp.routes)
		if dp.hasResid {
			subs = append(subs, subBkt{pb.l, 0, dp.parts[0]})
		}
		for hi, dk := range dp.hot {
			subs = append(subs, subBkt{pb.l, int(dk.dLen), dp.parts[hi+1]})
		}
	}

	nw := min(workers, max(1, len(subs)))
	scratches := make([]rdEncScratch, nw)
	for i := range scratches {
		scratches[i] = newRDEncScratch()
	}
	outs := make([][8][]byte, len(subs))
	rdRunParLPT(len(subs), nw, func(i int) int64 { return int64(len(subs[i].idxs)) * int64(max(1, subs[i].origLen-subs[i].stripLen)) }, func(wi, si int) {
		ws, sb := &scratches[wi], &subs[si]
		remL, nRows := sb.origLen-sb.stripLen, len(sb.idxs)
		if nRows == 0 || remL == 0 {
			outs[si][0] = []byte{0}
			return
		}
		for k := range ws.w {
			ws.w[k].Buf = ws.w[k].Buf[:0]
		}
		pkOffs := rdScanCorePKOffs(items, sb.idxs, sb.stripLen, remL, fast)
		var pkColGIDs [][]uint32
		var pkTxAccIdx [][]int16
		remBodyLen := remL

		if nPK := len(pkOffs); nPK > 0 {
			wSch, wMiss, wTag, wGlb, wRaw := &ws.w[0], &ws.w[1], &ws.w[2], &ws.w[3], &ws.w[4]
			wSch.PutByte(1)
			wSch.WriteUvarint(uint64(nPK))
			for _, off := range pkOffs {
				wSch.WriteUvarint(uint64(off))
			}
			remBodyLen = remL - 32*nPK
			needPK := nPK * nRows
			ws.pkGIDSlab, ws.pkAccSlab = slices.Grow(ws.pkGIDSlab[:0], needPK)[:needPK], slices.Grow(ws.pkAccSlab[:0], needPK)[:needPK]
			pkColGIDs, pkTxAccIdx = make([][]uint32, nPK), make([][]int16, nPK)

			for pki, off := range pkOffs {
				cGID, cAcc := ws.pkGIDSlab[pki*nRows:(pki+1)*nRows], ws.pkAccSlab[pki*nRows:(pki+1)*nRows]
				for ri, rIdx := range sb.idxs {
					cGID[ri], cAcc[ri] = InvalidGID, -1
					if gid, ok := fast.lookupNonZero(items[rIdx].data[sb.stripLen+off : sb.stripLen+off+32]); ok {
						cGID[ri] = gid
						if txI := items[rIdx].txIdx; true {
							if ti, ok2 := findInTxGIDs(txGIDSlab[txGIDOff[txI]:txGIDOff[txI+1]], gid); ok2 {
								cAcc[ri] = int16(ti)
							}
						}
					}
				}
				pkColGIDs[pki], pkTxAccIdx[pki] = cGID, cAcc

				predKind, predSlot := byte(0), byte(0)
				if nRows >= 16 {
					sN, bestH := min(nRows, 512), min(nRows, 512)/2
					for s := 0; s < 20; s++ {
						hp, hi := 0, 0
						for ri := 0; ri < sN; ri++ {
							if cGID[ri] == InvalidGID {
								continue
							}
							it := &items[sb.idxs[ri]]
							txG := txGIDSlab[txGIDOff[it.txIdx]:txGIDOff[it.txIdx+1]]
							if it.parentRawIdx >= 0 {
								if ai := rdAccIdx(rawAccs.Slice(it.parentRawIdx), s); ai >= 0 && txG[ai] == cGID[ri] {
									hp++
								}
							}
							if ai := rdAccIdx(rawAccs.Slice(it.rawIdx), s); ai >= 0 && txG[ai] == cGID[ri] {
								hi++
							}
						}
						if hp > bestH {
							bestH, predKind, predSlot = hp, 1, byte(s)
						}
						if hi > bestH {
							bestH, predKind, predSlot = hi, 2, byte(s)
						}
					}
				}
				wSch.PutByte(predKind)
				if predKind == 0 {
					for ri, rIdx := range sb.idxs {
						it := &items[rIdx]
						rdEmitRawPK(txGIDSlab[txGIDOff[it.txIdx]:txGIDOff[it.txIdx+1]], cGID[ri], it.data[sb.stripLen+off:sb.stripLen+off+32], wTag, wGlb, wRaw)
					}
				} else {
					s, isPar := int(predSlot), predKind == 1
					wSch.PutByte(predSlot)
					match := func(ri, rIdx int) bool {
						if cGID[ri] == InvalidGID {
							return false
						}
						it := &items[rIdx]
						accIdx := it.rawIdx
						if isPar {
							if it.parentRawIdx < 0 {
								return false
							}
							accIdx = it.parentRawIdx
						}
						ai := rdAccIdx(rawAccs.Slice(accIdx), s)
						return ai >= 0 && txGIDSlab[txGIDOff[it.txIdx]+uint32(ai)] == cGID[ri]
					}
					allH := true
					for ri, rIdx := range sb.idxs {
						if !match(ri, rIdx) {
							allH = false
							break
						}
					}
					wSch.PutByte(b2u8(allH))
					if !allH {
						for ri, rIdx := range sb.idxs {
							if match(ri, rIdx) {
								wMiss.PutByte(0)
							} else {
								wMiss.PutByte(1)
								it := &items[rIdx]
								rdEmitRawPK(txGIDSlab[txGIDOff[it.txIdx]:txGIDOff[it.txIdx+1]], cGID[ri], it.data[sb.stripLen+off:sb.stripLen+off+32], wTag, wGlb, wRaw)
							}
						}
					}
				}
			}
			if remBodyLen > 0 {
				rdStripBodyRows(nRows, remBodyLen, pkOffs, func(ri int) []byte { return items[sb.idxs[ri]].data[sb.stripLen:] }, &ws.bodySlab, &ws.bodyRows)
			}
		} else {
			ws.w[0].PutByte(0)
			ws.bodyRows = slices.Grow(ws.bodyRows[:0], nRows)[:nRows]
			for ri, rIdx := range sb.idxs {
				ws.bodyRows[ri] = items[rIdx].data[sb.stripLen:]
			}
		}
		if remBodyLen > 0 {
			encodeCoreBody(ws, ws.bodyRows, remBodyLen, sb.idxs, items, pkColGIDs, pkTxAccIdx, rawAccs, txGIDSlab, txGIDOff, &txSrc)
		}
		rdCommitWriters(ws.w[:], outs[si][:])
	})

	subSizes, cat := rdConcatChannels(8, true, func(i, k int) []byte { return outs[i][k] }, len(outs))
	mainStruct := PackSubStreams(
		lenW.Buf, discMeta.Buf, routeW.Buf, subSizes,
		cat[0], cat[1], cat[2], cat[3],
		cat[5], cat[6], cat[7], spanBlob, vecBlob,
	)
	return PackSubStreams(cbBlob, mainStruct, idx.fallback, cat[4])
}

// =============================================================================
// 8. TWO-STAGE DECODER (SINGLE-GROW CONCURRENT VEC + CORE -> SPAN)
// =============================================================================

type rdMainRef struct {
	insIdx, txIdx, progGID uint32
	rawIdx, parentRawIdx   int
}

type RawDataStageReader struct {
	mainStruct, fallback, pkRaw []byte
}

func DecodeRawInstrDataCB(data []byte, d *GlobalDict, out *DecodedArchive) (*RawDataStageReader, error) {
	if len(data) == 0 {
		return &RawDataStageReader{}, nil
	}
	subs, err := UnpackSubStreams(data, 4)
	if err != nil {
		return nil, err
	}
	if cbGID := d.ComputeBudgetGID; cbGID != InvalidGID && len(subs[0]) > 0 {
		var cbInsIdxs, cbFPs []uint32
		rdWalkDecodedRawInstrs(out, nil, func(insIdx, txIdx, _, progGID, _ uint32, _, _ int, isInner bool) {
			if !isInner && progGID == cbGID && !out.Instrs[insIdx].RawIsRaw() {
				fp := InvalidGID
				if tx := &out.Txs[txIdx]; tx.AKCount > 0 {
					fp = out.AKs[tx.AKStart].PK
				}
				cbInsIdxs, cbFPs = append(cbInsIdxs, insIdx), append(cbFPs, fp)
			}
		})
		if err := decodeCB2(subs[0], cbInsIdxs, cbFPs, out); err != nil {
			return nil, err
		}
	}
	return &RawDataStageReader{subs[1], subs[2], subs[3]}, nil
}

func DecodeRawInstrDataMain(dr *RawDataStageReader, d *GlobalDict, rawAccs RawAccCSR, out *DecodedArchive, workers int) error {
	if dr == nil {
		return nil
	}
	workers, cbGID := resolveWorkers(workers), d.ComputeBudgetGID
	txMap, mainRefs := make([]uint32, 0, len(out.Txs)), make([]rdMainRef, 0, len(out.Instrs)/2)
	var fallbackIdxs []uint32
	rdWalkDecodedRawInstrs(out, func(ti uint32) uint32 {
		denseTx := uint32(len(txMap))
		txMap = append(txMap, ti)
		return denseTx
	}, func(insIdx, _, denseTx, progGID, _ uint32, rawIdx, parRawIdx int, isInner bool) {
		if out.Instrs[insIdx].RawIsRaw() {
			fallbackIdxs = append(fallbackIdxs, insIdx)
		} else if isInner || cbGID == InvalidGID || progGID != cbGID {
			mainRefs = append(mainRefs, rdMainRef{insIdx, denseTx, progGID, rawIdx, parRawIdx})
		}
	})
	if len(fallbackIdxs) > 0 {
		sFB := newBinScanner(dr.fallback)
		for _, insIdx := range fallbackIdxs {
			b := sFB.bytes(int(sFB.uvarint()))
			if sFB.err != nil {
				return sFB.err
			}
			off := uint32(len(out.RawBytes))
			out.RawBytes = append(out.RawBytes, b...)
			out.Instrs[insIdx].DataOff, out.Instrs[insIdx].DataLen = off, uint32(len(b))
		}
	}
	if len(mainRefs) == 0 {
		return nil
	}
	subs13, err := UnpackSubStreams(dr.mainStruct, 13)
	if err != nil {
		return err
	}
	vecPlan, err := planVecUnroll(subs13[12], mainRefs)
	if err != nil {
		return fmt.Errorf("solpack: plan vec: %w", err)
	}
	afterVec := mainRefs
	if vecPlan.nHandled > 0 {
		afterVec = make([]rdMainRef, 0, len(mainRefs)-vecPlan.nHandled)
		for i, ref := range mainRefs {
			if !vecPlan.handled[i] {
				afterVec = append(afterVec, ref)
			}
		}
	}
	spPlan, err := parseIntraTxSpans(subs13[11], afterVec)
	if err != nil {
		return fmt.Errorf("solpack: parse span: %w", err)
	}
	coreRefs := afterVec
	if len(spPlan.items) > 0 {
		coreRefs = make([]rdMainRef, 0, len(afterVec)-len(spPlan.items))
		for i, ref := range afterVec {
			if !spPlan.isRef[i] {
				coreRefs = append(coreRefs, ref)
			}
		}
	}
	corePlan, err := planCoreMain(subs13[:11], dr.pkRaw, coreRefs)
	if err != nil {
		return fmt.Errorf("solpack: plan core: %w", err)
	}

	vecBase := uint32(len(out.RawBytes))
	coreBase, spanBase := vecBase+vecPlan.totBytes, vecBase+vecPlan.totBytes+corePlan.totBytes
	totAll := vecPlan.totBytes + corePlan.totBytes + spPlan.totBytes
	out.RawBytes = slices.Grow(out.RawBytes, int(totAll))[:int(vecBase)+int(totAll)]

	var vecErr error
	var wg sync.WaitGroup
	if len(vecPlan.grps) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			vecErr = execVecUnroll(vecPlan, vecBase, mainRefs, out, txMap, d.Pubkeys, workers)
		}()
	}
	coreErr := execCoreMain(corePlan, coreBase, coreRefs, d.Pubkeys, rawAccs, out, txMap, workers)
	wg.Wait()
	if err := rdFirstErr(vecErr, coreErr); err != nil {
		return fmt.Errorf("solpack: decode main: %w", err)
	}
	return execIntraTxSpans(spPlan, spanBase, afterVec, out, len(txMap), workers)
}

type rdDecSub struct {
	origLen, stripLen int
	relOff            uint32
	disc              rdDiscKey
	idxs              []int
	slices            [8][]byte
}

type rdCoreDecPlan struct {
	dSubs    []rdDecSub
	totBytes uint32
}

func planCoreMain(subs [][]byte, pkRawBytes []byte, refs []rdMainRef) (*rdCoreDecPlan, error) {
	if len(refs) == 0 {
		return &rdCoreDecPlan{}, nil
	}
	_, progIdxs := groupRawByProg(len(refs), func(i int) uint32 { return rdProgInnerKey(refs[i].progGID, refs[i].parentRawIdx) })
	sLen, sDisc, sRoute, sSubSizes := newBinScanner(subs[0]), newBinScanner(subs[1]), newBinScanner(subs[2]), newBinScanner(subs[3])
	plBuckets := rdGroupByLen(progIdxs, func(_ int) int { return int(sLen.uvarint()) })
	if sLen.err != nil {
		return nil, sLen.err
	}
	var dSubs []rdDecSub
	totBytes := uint32(0)
	for _, pb := range plBuckets {
		idxs, l, tag := pb.idxs, pb.l, sDisc.uvarint()
		if sDisc.err != nil {
			return nil, sDisc.err
		}
		if tag == 0 {
			dSubs, totBytes = append(dSubs, rdDecSub{origLen: l, relOff: totBytes, idxs: idxs}), totBytes+uint32(len(idxs)*l)
			continue
		}
		nHot, hasResid := int(tag>>1), (tag&1) != 0
		hots := make([]rdDiscKey, nHot)
		for hi := 0; hi < nHot; hi++ {
			dl := sDisc.u8()
			hots[hi].dLen = dl
			copy(hots[hi].d[:], sDisc.bytes(int(dl)))
		}
		parts := make([][]int, nHot+1)
		if nHot+int(b2u8(hasResid)) == 1 {
			parts[1] = idxs
		} else {
			for _, idx := range idxs {
				sid := int(sRoute.uvarint())
				if !hasResid {
					sid++
				}
				parts[sid] = append(parts[sid], idx)
			}
		}
		if hasResid {
			dSubs, totBytes = append(dSubs, rdDecSub{origLen: l, relOff: totBytes, idxs: parts[0]}), totBytes+uint32(len(parts[0])*l)
		}
		for hi, dk := range hots {
			dSubs, totBytes = append(dSubs, rdDecSub{origLen: l, stripLen: int(dk.dLen), relOff: totBytes, disc: dk, idxs: parts[hi+1]}), totBytes+uint32(len(parts[hi+1])*l)
		}
	}
	sc := [8]binScanner{
		newBinScanner(subs[4]), newBinScanner(subs[5]), newBinScanner(subs[6]), newBinScanner(subs[7]),
		newBinScanner(pkRawBytes), newBinScanner(subs[8]), newBinScanner(subs[9]), newBinScanner(subs[10]),
	}
	for si := range dSubs {
		maskU := sSubSizes.uvarint()
		for k := 0; k < 8; k++ {
			if maskU&(1<<uint(k)) != 0 {
				dSubs[si].slices[k] = sc[k].bytes(int(sSubSizes.uvarint()))
			}
		}
	}
	if err := rdFirstErr(sDisc.err, sRoute.err, sSubSizes.err, rdScannersErr(sc[:])); err != nil {
		return nil, err
	}
	return &rdCoreDecPlan{dSubs, totBytes}, nil
}

type rdDecScratch struct {
	bodySlab  []byte
	ord       []int
	radTmp    []int
	ks        []uint32
	pkGIDSlab []uint32
	pkAccSlab []int16
	valsSlab  []uint64
	res       []uint64
	used      []bool
	lastU64   map[uint32]uint64
	poolCache rdMetaPoolCache
}

func execCoreMain(
	plan *rdCoreDecPlan, coreBase uint32, refs []rdMainRef, globalPKs [][32]byte,
	rawAccs RawAccCSR, out *DecodedArchive, txMap []uint32, workers int,
) error {
	dSubs := plan.dSubs
	if len(dSubs) == 0 {
		return nil
	}
	outTxs, outAKs, txSrc := out.Txs, out.AKs, rdTxSource{out: out, txMap: txMap}
	nw := min(workers, len(dSubs))
	scratches := make([]rdDecScratch, nw)
	for wi := range scratches {
		scratches[wi].lastU64 = make(map[uint32]uint64, 128)
		scratches[wi].poolCache.init()
	}
	var firstErr atomic.Pointer[error]
	rdRunParLPT(len(dSubs), nw, func(i int) int64 { return int64(len(dSubs[i].idxs)) * int64(max(1, dSubs[i].origLen)) }, func(wi, si int) {
		if firstErr.Load() != nil {
			return
		}
		ds, sb := &scratches[wi], &dSubs[si]
		nRows, remL, outBase := len(sb.idxs), sb.origLen-sb.stripLen, coreBase+sb.relOff
		if nRows == 0 || remL == 0 {
			for ri, idx := range sb.idxs {
				ins := &out.Instrs[refs[idx].insIdx]
				if sb.origLen == 0 {
					ins.DataOff, ins.DataLen = 0, 0
				} else {
					off := outBase + uint32(ri*sb.origLen)
					copy(out.RawBytes[off:off+uint32(sb.origLen)], sb.disc.d[:sb.stripLen])
					ins.DataOff, ins.DataLen = off, uint32(sb.origLen)
				}
			}
			return
		}
		var sc [8]binScanner
		for k := 0; k < 8; k++ {
			sc[k] = newBinScanner(sb.slices[k])
		}
		sSch, sMiss, sTag, sGlb, sPKRaw, sBM, sVar, sPay := &sc[0], &sc[1], &sc[2], &sc[3], &sc[4], &sc[5], &sc[6], &sc[7]

		var pkOffs []int
		var pkCols []rdPKCol
		var pkColGIDs [][]uint32
		var pkTxAccIdx [][]int16
		remBodyLen := remL

		if sSch.u8() == 1 {
			pkOffs = rdReadPKOffs(sSch)
			if sSch.err != nil {
				firstErr.CompareAndSwap(nil, &sSch.err)
				return
			}
			nPK := len(pkOffs)
			remBodyLen = remL - 32*nPK
			needPK := nPK * nRows
			ds.pkGIDSlab, ds.pkAccSlab = slices.Grow(ds.pkGIDSlab[:0], needPK)[:needPK], slices.Grow(ds.pkAccSlab[:0], needPK)[:needPK]
			pkCols, pkColGIDs, pkTxAccIdx = make([]rdPKCol, nPK), make([][]uint32, nPK), make([][]int16, nPK)

			for pki := 0; pki < nPK; pki++ {
				col, cAcc := &pkCols[pki], ds.pkAccSlab[pki*nRows:(pki+1)*nRows]
				col.gids = ds.pkGIDSlab[pki*nRows : (pki+1)*nRows]
				pkKind := sSch.u8()
				if pkKind == 0 {
					for ri, idx := range sb.idxs {
						tx := &outTxs[txMap[refs[idx].txIdx]]
						cAcc[ri] = rdDecodePKTag(sTag, sGlb, sPKRaw, outAKs[tx.AKStart:tx.AKStart+uint32(tx.AKCount)], col, ri, true)
					}
				} else if pkKind <= 2 {
					s, allH, isPar := int(sSch.u8()), sSch.u8(), pkKind == 1
					for ri, idx := range sb.idxs {
						ref := &refs[idx]
						tx := &outTxs[txMap[ref.txIdx]]
						aks := outAKs[tx.AKStart : tx.AKStart+uint32(tx.AKCount)]
						if allH != 0 || sMiss.u8() == 0 {
							accIdx := ref.rawIdx
							if isPar {
								accIdx = ref.parentRawIdx
							}
							ai := rawAccs.Slice(accIdx)[s]
							col.gids[ri], cAcc[ri] = aks[ai].PK, int16(ai)
						} else {
							cAcc[ri] = rdDecodePKTag(sTag, sGlb, sPKRaw, aks, col, ri, true)
						}
					}
				} else {
					err := fmt.Errorf("solpack: unknown pkKind %d", pkKind)
					firstErr.CompareAndSwap(nil, &err)
					return
				}
				pkColGIDs[pki], pkTxAccIdx[pki] = col.gids, cAcc
			}
		}
		if err := rdScannersErr(sc[:5]); err != nil {
			firstErr.CompareAndSwap(nil, &err)
			return
		}
		if remBodyLen > 0 {
			needB := nRows * remBodyLen
			ds.bodySlab = slices.Grow(ds.bodySlab[:0], needB)[:needB]
			bodySlab := ds.bodySlab
			if hdr := sBM.u8(); sBM.err == nil && hdr&0x1F == 0 {
				copy(bodySlab, sPay.bytes(needB))
			} else if sBM.err == nil {
				var sortKey byte
				if hdr&0x80 != 0 {
					sortKey = sBM.u8()
				}
				ds.ord = rdFillOrd(ds.ord, nRows)
				if sortKey != 0 && nRows >= 32 {
					ds.ks, ds.radTmp = slices.Grow(ds.ks[:0], nRows)[:nRows], slices.Grow(ds.radTmp[:0], nRows)[:nRows]
					rdFillDecKeys(ds.ks, sortKey-1, sb.idxs, refs, pkColGIDs, rawAccs, out, txMap)
					rdRadixSortU32(ds.ord, ds.radTmp, ds.ks)
				}
				ord := ds.ord

				nC := int(sBM.uvarint())
				type colSpec struct {
					off        int
					op, p1, p2 uint8
				}
				specs := make([]colSpec, nC)
				ds.used = slices.Grow(ds.used[:0], remBodyLen)[:remBodyLen]
				clear(ds.used)
				for ci := 0; ci < nC; ci++ {
					off, op := int(sBM.uvarint()), sBM.u8()
					var p1, p2 uint8
					if int(op) < len(sfOpNParams) {
						if sfOpNParams[op] >= 1 {
							p1 = sBM.u8()
						}
						if sfOpNParams[op] >= 2 {
							p2 = sBM.u8()
						}
					}
					specs[ci] = colSpec{off, op, p1, p2}
					for p := off; p < off+8; p++ {
						ds.used[p] = true
					}
				}

				ds.valsSlab, ds.res = slices.Grow(ds.valsSlab[:0], nC*nRows)[:nC*nRows], slices.Grow(ds.res[:0], nRows)[:nRows]
				res, lastU64 := ds.res, ds.lastU64

				for ci := 0; ci < nC && sBM.err == nil && sVar.err == nil && sPay.err == nil; ci++ {
					sp, vals := &specs[ci], ds.valsSlab[ci*nRows:(ci+1)*nRows]
					if sfIsTagOp(sp.op) {
						cFlag := sBM.u8()
						var constT byte
						var tags []byte
						if cFlag == 1 {
							constT = sBM.u8()
						} else {
							tags = sPay.bytes(nRows)
						}
						if sBM.err != nil || sPay.err != nil {
							break
						}
						if sp.op == sfOpTxAllPool {
							for ri, origR := range ord {
								tg := constT
								if cFlag == 0 {
									tg = tags[ri]
								}
								if tg == 255 {
									vals[ri] = 0
								} else if tg == 0 {
									vals[ri] = sVar.uvarint()
								} else {
									vals[ri] = ds.poolCache.getAt(&txSrc, refs[sb.idxs[origR]].txIdx, int(tg-1))
								}
							}
						} else {
							p1, isUp := sp.p1, sp.op == sfOpBpsUp
							for ri, origR := range ord {
								tg := constT
								if cFlag == 0 {
									tg = tags[ri]
								}
								switch tg {
								case 254:
									vals[ri] = 0
								case 255:
									vals[ri] = 1
								case 253:
									vals[ri] = ^uint64(0)
								case 0:
									vals[ri] = sVar.uvarint()
								default:
									ref := &refs[sb.idxs[origR]]
									ar, _ := txSrc.at(ref.txIdx).acctAbsDOrBal(rdSlotAccIdx(p1, origR, ref.rawIdx, ref.parentRawIdx, rawAccs, pkTxAccIdx))
									vals[ri] = rdBpsPred(ar, int(tg-1), isUp) + uint64(ZigZagDecode(sVar.uvarint()))
								}
							}
						}
					} else {
						rdReadColResInto(sBM, sVar, sPay, res)
						if sBM.err != nil || sVar.err != nil || sPay.err != nil {
							break
						}
						switch sp.op {
						case sfOpRaw:
							copy(vals, res)
						case sfOpAcctDelta:
							for ri, origR := range ord {
								ref := &refs[sb.idxs[origR]]
								pv, _ := txSrc.at(ref.txIdx).acctVal(rdSlotAccIdx(sp.p1, origR, ref.rawIdx, ref.parentRawIdx, rawAccs, pkTxAccIdx), sp.p2)
								vals[ri] = pv + uint64(ZigZagDecode(res[ri]))
							}
						case sfOpKeyedDelta:
							clear(lastU64)
							reuseSortK := sortKey != 0 && nRows >= 32 && sp.p1 == sortKey-1
							for ri, origR := range ord {
								var k uint32
								if reuseSortK {
									k = ds.ks[origR]
								} else {
									k = rdDecKeyVal(sp.p1, origR, &refs[sb.idxs[origR]], pkColGIDs, rawAccs, out, txMap)
								}
								if prev, ok := lastU64[k]; ok {
									vals[ri] = prev + uint64(ZigZagDecode(res[ri]))
								} else {
									vals[ri] = res[ri]
								}
								lastU64[k] = vals[ri]
							}
						case sfOpMulDiv10kCeil, sfOpMulDiv10kFloor:
							av, bv, ceil := ds.valsSlab[int(sp.p1)*nRows:(int(sp.p1)+1)*nRows], ds.valsSlab[int(sp.p2)*nRows:(int(sp.p2)+1)*nRows], sp.op == sfOpMulDiv10kCeil
							for ri := 0; ri < nRows; ri++ {
								vals[ri] = rdMulDiv10k(av[ri], bv[ri], ceil) + uint64(ZigZagDecode(res[ri]))
							}
						default:
							sBM.err = fmt.Errorf("solpack: unknown sfOp %d", sp.op)
						}
					}
					for ri, origR := range ord {
						binary.LittleEndian.PutUint64(bodySlab[origR*remBodyLen+sp.off:], vals[ri])
					}
				}
				var sortKS []uint32
				if sortKey != 0 && nRows >= 32 {
					sortKS = ds.ks
				}
				rdReadConstAndRem(sBM, sPay, remBodyLen, ds.used, bodySlab, ord, nRows, sortKS)
			}
			if err := rdScannersErr(sc[5:]); err != nil {
				firstErr.CompareAndSwap(nil, &err)
				return
			}
		}
		for ri, idx := range sb.idxs {
			off := outBase + uint32(ri*sb.origLen)
			buf := out.RawBytes[off : off+uint32(sb.origLen)]
			copy(buf[:sb.stripLen], sb.disc.d[:sb.stripLen])
			var src []byte
			if remBodyLen > 0 {
				src = ds.bodySlab[ri*remBodyLen : (ri+1)*remBodyLen]
			}
			if len(pkOffs) == 0 {
				copy(buf[sb.stripLen:], src)
			} else {
				rdStitchPKCols(buf[sb.stripLen:], src, pkOffs, pkCols, globalPKs, ri)
			}
			out.Instrs[refs[idx].insIdx].DataOff, out.Instrs[refs[idx].insIdx].DataLen = off, uint32(sb.origLen)
		}
	})
	if ep := firstErr.Load(); ep != nil {
		return *ep
	}
	return nil
}
