package solpack

import (
	"fmt"
	"slices"
	"sort"
	"sync/atomic"
	"unsafe"
)

// =============================================================================
// SLPK v11 Section 10: SecRawInstrAccounts + Shared Zero-GC-Pointer RawAccCSR
// =============================================================================

type RawAccCSR struct {
	Data []uint8
	Off  []uint32
}

func (c RawAccCSR) Len() int            { return max(0, len(c.Off)-1) }
func (c RawAccCSR) Slice(i int) []uint8 { return c.Data[c.Off[i]:c.Off[i+1]] }

type rawAccRec struct {
	txIdx, progGID, parProgGID uint32
	parentRawIdx               int32
	isInner                    bool
}

type rdTxLoc struct {
	ai int
	ti uint32
}

type RawAccArenaIndex struct {
	txGIDSlab, txGIDOff []uint32
	txLocs              []rdTxLoc
	accCSR              RawAccCSR
	recs                []rawAccRec
	extGIDs, fallback   []byte
	cbItems             []rdCBItem
	mainItems           []rdMainItem
}

func findInTxGIDs(txGIDs []uint32, targetGID uint32) (int, bool) {
	for i, lim := 0, min(len(txGIDs), 255); i < lim; i++ {
		if txGIDs[i] == targetGID {
			return i, true
		}
	}
	return -1, false
}

func findInTxAKs(aks []CompactAK, targetGID uint32) (int, bool) {
	for i, lim := 0, min(len(aks), 255); i < lim; i++ {
		if aks[i].PK == targetGID {
			return i, true
		}
	}
	return -1, false
}

func groupRawByKey[K uint32 | uint64](n int, keyAt func(i int) K) ([]K, [][]int) {
	totCnt := make(map[K]int, 512)
	for i := 0; i < n; i++ {
		totCnt[keyAt(i)]++
	}
	keys := make([]K, 0, len(totCnt))
	for k := range totCnt {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	rank, idxs, slab, off := make(map[K]int, len(keys)), make([][]int, len(keys)), make([]int, n), 0
	for r, k := range keys {
		c := totCnt[k]
		rank[k], idxs[r], off = r, slab[off:off:off+c], off+c
	}
	for i := 0; i < n; i++ {
		r := rank[keyAt(i)]
		idxs[r] = append(idxs[r], i)
	}
	return keys, idxs
}

func groupRawByProg(n int, progAt func(i int) uint32) ([]uint32, [][]int) {
	if n == 0 {
		return nil, nil
	}
	var maxK uint32
	for i := 0; i < n; i++ {
		maxK = max(maxK, progAt(i))
	}
	if maxK >= 1<<20 {
		return groupRawByKey(n, progAt)
	}
	cnt, nUniq := make([]int32, int(maxK)+1), 0
	for i := 0; i < n; i++ {
		if k := progAt(i); cnt[k] == 0 {
			nUniq, cnt[k] = nUniq+1, 1
		} else {
			cnt[k]++
		}
	}
	keys, idxs, slab, off := make([]uint32, 0, nUniq), make([][]int, nUniq), make([]int, n), 0
	for k, c := range cnt {
		if c > 0 {
			r := len(keys)
			keys, idxs[r], off, cnt[k] = append(keys, uint32(k)), slab[off:off:off+int(c)], off+int(c), int32(r)
		}
	}
	for i := 0; i < n; i++ {
		r := cnt[progAt(i)]
		idxs[r] = append(idxs[r], i)
	}
	return keys, idxs
}

func raPairKey(progGID uint32, isInner bool, parProgGID uint32) uint64 {
	if !isInner {
		return uint64(progGID) << 32
	}
	return (uint64(progGID) << 32) | (uint64(parProgGID) + 1)
}

func b2u8(v bool) byte {
	if v {
		return 1
	}
	return 0
}

func rdWalkDecodedRawInstrs(out *DecodedArchive, onTx func(txIdx uint32) uint32, onRaw func(insIdx, txIdx, denseTx, progGID, parProgGID uint32, rawIdx, parRawIdx int, isInner bool)) {
	rawCur := 0
	for bi := range out.Blocks {
		if blk := &out.Blocks[bi]; !blk.HasFallback {
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &out.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					continue
				}
				denseTx := uint32(0)
				if onTx != nil {
					denseTx = onTx(ti)
				}
				topN := int(tx.TopInsCount)
				var topRawStack [64]int
				topRawIdx := rdAllocTopRaw(topN, &topRawStack)
				for j := 0; j < topN; j++ {
					if idx := tx.TopInsStart + uint32(j); !out.Instrs[idx].IsParsed() {
						topRawIdx[j] = rawCur
						onRaw(idx, ti, denseTx, out.Instrs[idx].ProgPK, 0, rawCur, -1, false)
						rawCur++
					}
				}
				for g := uint32(0); g < uint32(tx.InGrpCount); g++ {
					grp := &out.InGrps[tx.InGrpStart+g]
					parRaw, parPG := -1, uint32(0)
					if int(grp.TopIndex) < topN {
						parRaw, parPG = topRawIdx[grp.TopIndex], out.Instrs[tx.TopInsStart+grp.TopIndex].ProgPK
					}
					for k := uint32(0); k < uint32(grp.InsCount); k++ {
						if idx := grp.InsStart + k; !out.Instrs[idx].IsParsed() {
							onRaw(idx, ti, denseTx, out.Instrs[idx].ProgPK, parPG, rawCur, parRaw, true)
							rawCur++
						}
					}
				}
			}
		}
	}
}

func rdCommitWriters(ws []ByteWriter, dst [][]byte) {
	tot := 0
	for i := range ws {
		tot += len(ws[i].Buf)
	}
	flat, off := make([]byte, tot), 0
	for i := range ws {
		if n := len(ws[i].Buf); n > 0 {
			copy(flat[off:off+n], ws[i].Buf)
			dst[i], off = flat[off:off+n], off+n
		} else {
			dst[i] = nil
		}
	}
}

func rdConcatChannels(nCh int, sparseMask bool, get func(i, k int) []byte, nItems int) ([]byte, [][]byte) {
	tot := make([]int, nCh)
	for i := 0; i < nItems; i++ {
		for k := 0; k < nCh; k++ {
			tot[k] += len(get(i, k))
		}
	}
	szW, cat := NewByteWriter(nItems*(nCh+2)), make([][]byte, nCh)
	for k := 0; k < nCh; k++ {
		cat[k] = make([]byte, 0, tot[k])
	}
	for i := 0; i < nItems; i++ {
		if sparseMask {
			var mask uint16
			for k := 0; k < nCh; k++ {
				if len(get(i, k)) > 0 {
					mask |= 1 << uint(k)
				}
			}
			szW.WriteUvarint(uint64(mask))
		}
		for k := 0; k < nCh; k++ {
			if b := get(i, k); !sparseMask || len(b) > 0 {
				szW.WriteUvarint(uint64(len(b)))
				cat[k] = append(cat[k], b...)
			}
		}
	}
	return szW.Buf, cat
}

func BuildRawAccArenaIndex(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict) *RawAccArenaIndex {
	estRaw, estAccs, estTxs, estAKs := 0, 0, 0, 0
	for _, a := range arenas {
		estRaw, estAccs, estTxs, estAKs = estRaw+len(a.Instrs)/2, estAccs+len(a.RawAccPKs), estTxs+len(a.Txs), estAKs+len(a.AKs)
	}
	txGIDSlab, txGIDOff := make([]uint32, 0, estAKs), make([]uint32, 1, estTxs+1)
	txLocs, recs := make([]rdTxLoc, 0, estTxs), make([]rawAccRec, 0, estRaw)
	accData, accOff := make([]uint8, 0, estAccs), make([]uint32, 1, estRaw+1)
	extGIDsW, fallbackW := NewByteWriter(256), NewByteWriter(64)
	cbItems, mainItems := make([]rdCBItem, 0, estTxs), make([]rdMainItem, 0, estRaw)
	pkEnc, cbGID, txCur := NewPubkeyRefEncoder(d.PubkeyID, len(d.Pubkeys)), d.ComputeBudgetGID, uint32(0)

	for ai, a := range arenas {
		m := l2g[ai]
		for bi := range a.Blocks {
			if blk := &a.Blocks[bi]; !blk.HasFallback {
				for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
					tx := &a.Txs[ti]
					if tx.Flags&TxFlagRawFallback != 0 {
						continue
					}
					pkEnc.ResetTxLocal(len(a.LocalPKs))
					fp := InvalidGID
					for k := 0; k < int(tx.AKCount); k++ {
						lpk := a.AKs[tx.AKStart+uint32(k)].PK
						gid := m[lpk]
						if k == 0 {
							fp = gid
						}
						txGIDSlab = append(txGIDSlab, gid)
						if k < 255 {
							pkEnc.SetLocal(lpk, gid, uint8(k))
						}
					}
					txGIDOff, txLocs = append(txGIDOff, uint32(len(txGIDSlab))), append(txLocs, rdTxLoc{ai, ti})
					topN := int(tx.TopInsCount)
					var topRawStack [64]int
					topRawIdx := rdAllocTopRaw(topN, &topRawStack)
					addIns := func(ins *CompactInstr, isIn bool, parRaw int32, parPG uint32) int {
						if ins.IsParsed() {
							return -1
						}
						rIdx := len(recs)
						for k := uint32(0); k < uint32(ins.AuxCount); k++ {
							lpk := a.RawAccPKs[ins.AuxStart+k]
							if idx, ok := pkEnc.LookupLocal(lpk); ok && idx < 0xFF {
								accData = append(accData, idx)
							} else {
								accData = append(accData, 0xFF)
								extGIDsW.WriteUvarint(uint64(m[lpk]))
							}
						}
						accOff = append(accOff, uint32(len(accData)))
						pg, data := m[ins.ProgPK], a.RawBytes[ins.DataOff:ins.DataOff+ins.DataLen]
						recs = append(recs, rawAccRec{txCur, pg, parPG, parRaw, isIn})
						if ins.RawIsRaw() {
							fallbackW.WriteLenBytes(data)
						} else if !isIn && cbGID != InvalidGID && pg == cbGID {
							cbItems = append(cbItems, rdCBItem{fp, data})
						} else {
							mainItems = append(mainItems, rdMainItem{txCur, pg, rIdx, int(parRaw), data})
						}
						return rIdx
					}
					for j := 0; j < topN; j++ {
						topRawIdx[j] = addIns(&a.Instrs[tx.TopInsStart+uint32(j)], false, -1, 0)
					}
					for g := uint32(0); g < uint32(tx.InGrpCount); g++ {
						grp := &a.InGrps[tx.InGrpStart+g]
						parRaw, parPG := int32(-1), uint32(0)
						if int(grp.TopIndex) < topN {
							parRaw, parPG = int32(topRawIdx[grp.TopIndex]), m[a.Instrs[tx.TopInsStart+grp.TopIndex].ProgPK]
						}
						for k := uint32(0); k < uint32(grp.InsCount); k++ {
							addIns(&a.Instrs[grp.InsStart+k], true, parRaw, parPG)
						}
					}
					txCur++
				}
			}
		}
	}
	return &RawAccArenaIndex{txGIDSlab, txGIDOff, txLocs, RawAccCSR{accData, accOff}, recs, extGIDsW.Buf, fallbackW.Buf, cbItems, mainItems}
}

type raPairSpec struct{ col, src int }

func raFindKPreds(l, sampleN int, idxs []int, accData []uint8, accOff []uint32, used, isParPred, isKey []bool, freq map[uint32]int, hitMat *[]int, txGFor func(int) []uint32) []raPairSpec {
	var remCand []int
	for col := 0; col < l; col++ {
		if !used[col] {
			remCand = append(remCand, col)
		}
	}
	if len(remCand) == 0 || l < 2 {
		return nil
	}
	*hitMat = slices.Grow((*hitMat)[:0], l*l)[:l*l]
	clear(*hitMat)
	hm := *hitMat
	var uID [1000]int16
	var seenGen [1000]uint16
	var lastVal [1000]uint32
	var curGen uint16
	for kc := 0; kc < l; kc++ {
		if used[kc] && !isParPred[kc] {
			continue
		}
		clear(freq)
		nValid, nUniq := 0, 0
		for ri := 0; ri < sampleN; ri++ {
			rIdx := idxs[ri]
			if ka, txG := accData[accOff[rIdx]+uint32(kc)], txGFor(rIdx); ka != 0xFF && int(ka) < len(txG) {
				kg := txG[ka]
				id, ok := freq[kg]
				if !ok {
					id, freq[kg], nUniq = nUniq, nUniq, nUniq+1
				}
				uID[ri], nValid = int16(id), nValid+1
			} else {
				uID[ri] = -1
			}
		}
		if nValid-nUniq < 12 {
			continue
		}
		for _, col := range remCand {
			if col == kc {
				continue
			}
			if curGen++; curGen == 0 {
				clear(seenGen[:])
				curGen = 1
			}
			g, hits, reps := curGen, 0, 0
			for ri := 0; ri < sampleN; ri++ {
				if u := uID[ri]; u >= 0 {
					rIdx := idxs[ri]
					if va, txG := accData[accOff[rIdx]+uint32(col)], txGFor(rIdx); va != 0xFF && int(va) < len(txG) {
						vg := txG[va]
						if seenGen[u] == g {
							reps++
							if lastVal[u] == vg {
								hits++
							}
						} else {
							seenGen[u] = g
						}
						lastVal[u] = vg
					}
				}
			}
			if hits >= 12 && reps > 0 && hits*100 >= reps*85 {
				hm[kc*l+col] = hits
			}
		}
	}
	var kPreds []raPairSpec
	for round := 0; round < 4; round++ {
		bestKC, bestSc := -1, 0
		for kc := 0; kc < l; kc++ {
			if (used[kc] && !isParPred[kc]) || isKey[kc] {
				continue
			}
			sc, base := 0, kc*l
			for _, col := range remCand {
				if !used[col] && !isKey[col] {
					sc += hm[base+col]
				}
			}
			if sc > bestSc {
				bestSc, bestKC = sc, kc
			}
		}
		if bestKC < 0 {
			break
		}
		isKey[bestKC] = true
		for _, col := range remCand {
			if !used[col] && !isKey[col] && hm[bestKC*l+col] > 0 {
				kPreds, used[col] = append(kPreds, raPairSpec{col, bestKC}), true
			}
		}
	}
	return kPreds
}

func EncodeRawInstrAccounts(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, workers int) []byte {
	return EncodeRawInstrAccountsWithIndex(arenas, l2g, d, nil, workers)
}

func EncodeRawInstrAccountsWithIndex(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, idx *RawAccArenaIndex, workers int) []byte {
	if idx == nil {
		idx = BuildRawAccArenaIndex(arenas, l2g, d)
	}
	recs := idx.recs
	if len(recs) == 0 {
		return nil
	}
	accData, accOff, txGIDSlab, txGIDOff := idx.accCSR.Data, idx.accCSR.Off, idx.txGIDSlab, idx.txGIDOff
	progKeys, progIdxs := groupRawByKey(len(recs), func(i int) uint64 {
		return raPairKey(recs[i].progGID, recs[i].isInner, recs[i].parProgGID)
	})
	type paBucket struct {
		l       int
		isInner bool
		idxs    []int
	}
	progLenW, buckets := NewByteWriter(len(recs)), make([]paBucket, 0, len(progKeys)*2)
	for r, pk := range progKeys {
		isIn := uint32(pk) != 0
		for _, lb := range rdGroupByLen(progIdxs[r:r+1], func(ri int) int {
			l := int(accOff[ri+1] - accOff[ri])
			progLenW.WriteUvarint(uint64(l))
			return l
		}) {
			if lb.l > 0 {
				buckets = append(buckets, paBucket{lb.l, isIn, lb.idxs})
			}
		}
	}

	type workerScratch struct {
		freq               map[uint32]int
		last               map[uint32]uint32
		tplFreq            map[string]int
		tplMap             map[string]uint8
		used, isPar, isKey []bool
		hitMat, missR      []int
		remBuf             []byte
		remRows            []string
		w                  [5]ByteWriter
	}
	nw := min(resolveWorkers(workers), max(1, len(buckets)))
	scratches := make([]workerScratch, nw)
	for i := range scratches {
		scratches[i] = workerScratch{
			freq: make(map[uint32]int, 64), last: make(map[uint32]uint32, 64),
			tplFreq: make(map[string]int, 128), tplMap: make(map[string]uint8, 128),
		}
	}
	encRes := make([][5][]byte, len(buckets))
	rdRunParLPT(len(buckets), nw, func(bi int) int64 { return int64(len(buckets[bi].idxs)) * int64(buckets[bi].l) }, func(wi, bi int) {
		ws, bkt := &scratches[wi], &buckets[bi]
		idxs, l, nR := bkt.idxs, bkt.l, len(bkt.idxs)
		for k := range ws.w {
			ws.w[k].Buf = ws.w[k].Buf[:0]
		}
		meta, missB, tplDict, tplIDs, resid := &ws.w[0], &ws.w[1], &ws.w[2], &ws.w[3], &ws.w[4]
		if nR < 16 {
			meta.PutByte(0)
			tplDict.WriteUvarint(0)
			for _, ri := range idxs {
				resid.WriteBytesRaw(accData[accOff[ri] : accOff[ri]+uint32(l)])
			}
			rdCommitWriters(ws.w[:], encRes[bi][:])
			return
		}

		meta.PutByte(1)
		sampleN := min(nR, 1000)
		ws.used, ws.isPar, ws.isKey = slices.Grow(ws.used[:0], l)[:l], slices.Grow(ws.isPar[:0], l)[:l], slices.Grow(ws.isKey[:0], l)[:l]
		clear(ws.used)
		clear(ws.isPar)
		clear(ws.isKey)
		used, isParPred, isKey, freq, last := ws.used, ws.isPar, ws.isKey, ws.freq, ws.last
		txGFor := func(rIdx int) []uint32 { txI := recs[rIdx].txIdx; return txGIDSlab[txGIDOff[txI]:txGIDOff[txI+1]] }

		var cPreds, pPreds []raPairSpec
		var aPreds []int
		for col := 0; col < l; col++ {
			clear(freq)
			topG, topC := uint32(0), 0
			for ri := 0; ri < sampleN; ri++ {
				if rIdx := idxs[ri]; true {
					if a, txG := accData[accOff[rIdx]+uint32(col)], txGFor(rIdx); a != 0xFF && int(a) < len(txG) {
						g := txG[a]
						cnt := freq[g] + 1
						freq[g] = cnt
						if cnt > topC || (cnt == topC && g < topG) {
							topC, topG = cnt, g
						}
					}
				}
			}
			if topC*2 >= sampleN {
				cPreds, used[col] = append(cPreds, raPairSpec{col, int(topG)}), true
			}
		}
		for col := 0; col < l; col++ {
			if used[col] {
				continue
			}
			h := 0
			for ri := 0; ri < sampleN; ri++ {
				if accData[accOff[idxs[ri]]+uint32(col)] == 0 {
					h++
				}
			}
			if h*2 >= sampleN {
				aPreds, used[col] = append(aPreds, col), true
			}
		}
		if bkt.isInner {
			maxPS := 0
			for ri := 0; ri < sampleN; ri++ {
				if p := recs[idxs[ri]].parentRawIdx; p >= 0 {
					maxPS = max(maxPS, int(accOff[p+1]-accOff[p]))
				}
			}
			for col := 0; col < l && maxPS > 0; col++ {
				if used[col] {
					continue
				}
				bestSlot, bestH := -1, sampleN*65-1
				for ps := 0; ps < min(maxPS, 48); ps++ {
					h := 0
					for ri := 0; ri < sampleN; ri++ {
						rIdx := idxs[ri]
						if p := recs[rIdx].parentRawIdx; p >= 0 && ps < int(accOff[p+1]-accOff[p]) &&
							accData[accOff[rIdx]+uint32(col)] == accData[accOff[p]+uint32(ps)] {
							h++
						}
					}
					if h*100 > bestH {
						bestH, bestSlot = h*100, ps
					}
				}
				if bestSlot >= 0 {
					pPreds, used[col], isParPred[col] = append(pPreds, raPairSpec{col, bestSlot}), true, true
				}
			}
		}
		kPreds := raFindKPreds(l, sampleN, idxs, accData, accOff, used, isParPred, isKey, freq, &ws.hitMat, txGFor)
		var remCols []int
		for col := 0; col < l; col++ {
			if !used[col] {
				remCols = append(remCols, col)
			}
		}

		emitFlags := func(col int, match func(rIdx int) bool) {
			allH := true
			for _, rIdx := range idxs {
				if !match(rIdx) {
					allH = false
					break
				}
			}
			meta.PutByte(b2u8(allH))
			if !allH {
				cu := uint32(col)
				for _, rIdx := range idxs {
					if match(rIdx) {
						missB.PutByte(0)
					} else {
						missB.PutByte(1)
						resid.PutByte(accData[accOff[rIdx]+cu])
					}
				}
			}
		}
		meta.WriteUvarint(uint64(len(cPreds)))
		for _, pr := range cPreds {
			meta.WriteUvarint(uint64(pr.col))
			meta.WriteUvarint(uint64(uint32(pr.src)))
			cu, gid := uint32(pr.col), uint32(pr.src)
			emitFlags(pr.col, func(rIdx int) bool {
				a := accData[accOff[rIdx]+cu]
				exp, ok := findInTxGIDs(txGFor(rIdx), gid)
				return a != 0xFF && ok && exp == int(a)
			})
		}
		meta.WriteUvarint(uint64(len(aPreds)))
		for _, col := range aPreds {
			meta.WriteUvarint(uint64(col))
			cu := uint32(col)
			emitFlags(col, func(rIdx int) bool { return accData[accOff[rIdx]+cu] == 0 })
		}
		meta.WriteUvarint(uint64(len(pPreds)))
		for _, pp := range pPreds {
			meta.WriteUvarint(uint64(pp.col))
			meta.PutByte(byte(pp.src))
			cu, ps := uint32(pp.col), pp.src
			emitFlags(pp.col, func(rIdx int) bool {
				p := recs[rIdx].parentRawIdx
				return p >= 0 && ps < int(accOff[p+1]-accOff[p]) && accData[accOff[rIdx]+cu] == accData[accOff[p]+uint32(ps)]
			})
		}
		meta.WriteUvarint(uint64(len(kPreds)))
		for _, kp := range kPreds {
			meta.WriteUvarint(uint64(kp.col))
			meta.WriteUvarint(uint64(kp.src))
		}

		if rl := len(remCols); rl <= 1 {
			tplDict.WriteUvarint(0)
			if rl == 1 {
				c0 := uint32(remCols[0])
				for _, rIdx := range idxs {
					resid.PutByte(accData[accOff[rIdx]+c0])
				}
			}
		} else {
			ws.remBuf, ws.remRows = slices.Grow(ws.remBuf[:0], nR*rl)[:nR*rl], slices.Grow(ws.remRows[:0], nR)[:nR]
			remBuf, remRows, tplFreq := ws.remBuf, ws.remRows, ws.tplFreq
			clear(tplFreq)
			for ri, rIdx := range idxs {
				o, base := accOff[rIdx], ri*rl
				for ci, col := range remCols {
					remBuf[base+ci] = accData[o+uint32(col)]
				}
				str := unsafe.String(&remBuf[base], rl)
				remRows[ri] = str
				tplFreq[str]++
			}
			var hot []string
			for str, cnt := range tplFreq {
				if cnt >= 2 {
					hot = append(hot, str)
				}
			}
			missRows := ws.missR[:0]
			if len(hot) == 0 {
				tplDict.WriteUvarint(0)
				for ci := 0; ci < rl; ci++ {
					for ri := 0; ri < nR; ri++ {
						resid.PutByte(remBuf[ri*rl+ci])
					}
				}
			} else {
				sort.Slice(hot, func(i, j int) bool {
					if tplFreq[hot[i]] != tplFreq[hot[j]] {
						return tplFreq[hot[i]] > tplFreq[hot[j]]
					}
					return hot[i] < hot[j]
				})
				hot = hot[:min(len(hot), 254)]
				clear(ws.tplMap)
				tplDict.WriteUvarint(uint64(len(hot)))
				for tid, str := range hot {
					ws.tplMap[str] = uint8(tid + 1)
					tplDict.Buf = append(tplDict.Buf, str...)
				}
				for ri, str := range remRows {
					if tid, ok := ws.tplMap[str]; ok {
						tplIDs.PutByte(tid)
					} else {
						tplIDs.PutByte(0)
						missRows = append(missRows, ri)
					}
				}
				ws.missR = missRows
				for ci := 0; ci < rl; ci++ {
					for _, ri := range missRows {
						resid.PutByte(remBuf[ri*rl+ci])
					}
				}
			}
		}

		for _, kp := range kPreds {
			clear(last)
			allRepHit, ks, kc := true, uint32(kp.src), uint32(kp.col)
			for _, rIdx := range idxs {
				o, txG := accOff[rIdx], txGFor(rIdx)
				ka, va := accData[o+ks], accData[o+kc]
				if ka == 0xFF || int(ka) >= len(txG) {
					continue
				}
				if prevG, ok := last[txG[ka]]; ok {
					if exp, ok2 := findInTxGIDs(txG, prevG); va == 0xFF || !ok2 || exp != int(va) {
						allRepHit = false
						break
					}
				} else if va != 0xFF && int(va) < len(txG) {
					last[txG[ka]] = txG[va]
				}
			}
			clear(last)
			meta.PutByte(b2u8(allRepHit))
			for _, rIdx := range idxs {
				o, txG := accOff[rIdx], txGFor(rIdx)
				ka, va := accData[o+ks], accData[o+kc]
				if ka == 0xFF || int(ka) >= len(txG) {
					resid.PutByte(va)
					continue
				}
				kg := txG[ka]
				if prevG, seen := last[kg]; !seen {
					resid.PutByte(va)
					if va != 0xFF && int(va) < len(txG) {
						last[kg] = txG[va]
					}
				} else if !allRepHit {
					if exp, ok2 := findInTxGIDs(txG, prevG); va != 0xFF && ok2 && exp == int(va) {
						missB.PutByte(0)
					} else {
						missB.PutByte(1)
						resid.PutByte(va)
						if va != 0xFF && int(va) < len(txG) {
							last[kg] = txG[va]
						}
					}
				}
			}
		}
		rdCommitWriters(ws.w[:], encRes[bi][:])
	})

	bktSizesW, cat := rdConcatChannels(5, false, func(i, k int) []byte { return encRes[i][k] }, len(encRes))
	return PackSubStreams(progLenW.Buf, bktSizesW, cat[0], cat[1], cat[2], cat[3], cat[4], idx.extGIDs)
}

func DecodeRawInstrAccounts(data []byte, out *DecodedArchive, workers int) (RawAccCSR, error) {
	type rawRef struct {
		insIdx, txIdx, progGID, parProgGID uint32
		parentRawIdx                       int32
		isInner                            bool
	}
	refs := make([]rawRef, 0, len(out.Instrs)/2)
	rdWalkDecodedRawInstrs(out, nil, func(insIdx, txIdx, _, progGID, parProgGID uint32, _, parRawIdx int, isInner bool) {
		refs = append(refs, rawRef{insIdx, txIdx, progGID, parProgGID, int32(parRawIdx), isInner})
	})
	if len(refs) == 0 {
		return RawAccCSR{}, nil
	}
	subs, err := UnpackSubStreams(data, 8)
	if err != nil {
		return RawAccCSR{}, err
	}
	progKeys, progIdxs := groupRawByKey(len(refs), func(i int) uint64 {
		return raPairKey(refs[i].progGID, refs[i].isInner, refs[i].parProgGID)
	})
	sLen, sSizes := newBinScanner(subs[0]), newBinScanner(subs[1])
	sCh := [5]binScanner{newBinScanner(subs[2]), newBinScanner(subs[3]), newBinScanner(subs[4]), newBinScanner(subs[5]), newBinScanner(subs[6])}
	sExt := newBinScanner(subs[7])

	type decBkt struct {
		l    int
		idxs []int
		ch   [5][]byte
	}
	itemLens, totalAccs := make([]uint16, len(refs)), 0
	var waves [2][]decBkt
	for r, pk := range progKeys {
		wIdx := int(b2u8(uint32(pk) != 0))
		for _, lb := range rdGroupByLen(progIdxs[r:r+1], func(idx int) int {
			l := int(sLen.uvarint())
			itemLens[idx], totalAccs = uint16(l), totalAccs+l
			return l
		}) {
			if lb.l > 0 {
				var ch [5][]byte
				for k := 0; k < 5; k++ {
					ch[k] = sCh[k].bytes(int(sSizes.uvarint()))
				}
				waves[wIdx] = append(waves[wIdx], decBkt{lb.l, lb.idxs, ch})
			}
		}
	}
	if err := rdFirstErr(sLen.err, sSizes.err, sCh[0].err, sCh[1].err, sCh[2].err, sCh[3].err, sCh[4].err); err != nil {
		return RawAccCSR{}, err
	}

	accData, accOff, pos := make([]uint8, totalAccs), make([]uint32, len(refs)+1), uint32(0)
	for i, l := range itemLens {
		accOff[i], pos = pos, pos+uint32(l)
	}
	accOff[len(refs)] = pos
	csr := RawAccCSR{accData, accOff}

	type decScratch struct {
		last              map[uint32]uint32
		used              []bool
		remCols, missIdxs []int
		kSpecs            []raPairSpec
	}
	var firstErr atomic.Pointer[error]
	workers = resolveWorkers(workers)
	for wiWave := range waves {
		buckets := waves[wiWave]
		if len(buckets) == 0 {
			continue
		}
		nw := min(workers, len(buckets))
		scratches := make([]decScratch, nw)
		for i := range scratches {
			scratches[i].last = make(map[uint32]uint32, 64)
		}
		rdRunParLPT(len(buckets), nw, func(bi int) int64 { return int64(len(buckets[bi].idxs)) * int64(buckets[bi].l) }, func(wi, bi int) {
			if firstErr.Load() != nil {
				return
			}
			ds, bkt := &scratches[wi], &buckets[bi]
			idxs, l := bkt.idxs, bkt.l
			sMeta, sMiss, sTD, sTID, sRes := newBinScanner(bkt.ch[0]), newBinScanner(bkt.ch[1]), newBinScanner(bkt.ch[2]), newBinScanner(bkt.ch[3]), newBinScanner(bkt.ch[4])
			if sMeta.u8() == 0 {
				for _, idx := range idxs {
					copy(accData[accOff[idx]:accOff[idx]+uint32(l)], sRes.bytes(l))
				}
				if err := rdFirstErr(sMeta.err, sRes.err); err != nil {
					firstErr.CompareAndSwap(nil, &err)
				}
				return
			}
			ds.used = slices.Grow(ds.used[:0], l)[:l]
			clear(ds.used)
			used := ds.used
			fillPred := func(col int, allH byte, pred func(idx int) uint8) {
				used[col] = true
				cu := uint32(col)
				for _, idx := range idxs {
					if allH != 0 || sMiss.u8() == 0 {
						accData[accOff[idx]+cu] = pred(idx)
					} else {
						accData[accOff[idx]+cu] = sRes.u8()
					}
				}
			}
			for ci := int(sMeta.uvarint()); ci > 0; ci-- {
				col, gid, allH := int(sMeta.uvarint()), uint32(sMeta.uvarint()), sMeta.u8()
				fillPred(col, allH, func(idx int) uint8 {
					tx := &out.Txs[refs[idx].txIdx]
					exp, _ := findInTxAKs(out.AKs[tx.AKStart:tx.AKStart+uint32(tx.AKCount)], gid)
					return uint8(exp)
				})
			}
			for ai := int(sMeta.uvarint()); ai > 0; ai-- {
				fillPred(int(sMeta.uvarint()), sMeta.u8(), func(int) uint8 { return 0 })
			}
			for pi := int(sMeta.uvarint()); pi > 0; pi-- {
				col, ps, allH := int(sMeta.uvarint()), uint32(sMeta.u8()), sMeta.u8()
				fillPred(col, allH, func(idx int) uint8 { return accData[accOff[refs[idx].parentRawIdx]+ps] })
			}
			nK := int(sMeta.uvarint())
			ds.kSpecs = slices.Grow(ds.kSpecs[:0], nK)[:nK]
			for ki := 0; ki < nK; ki++ {
				ds.kSpecs[ki] = raPairSpec{int(sMeta.uvarint()), int(sMeta.uvarint())}
				used[ds.kSpecs[ki].col] = true
			}
			remCols := ds.remCols[:0]
			for col := 0; col < l; col++ {
				if !used[col] {
					remCols = append(remCols, col)
				}
			}
			ds.remCols = remCols
			nTpl, rl := int(sTD.uvarint()), len(remCols)
			if rl == 1 {
				c0 := uint32(remCols[0])
				for _, idx := range idxs {
					accData[accOff[idx]+c0] = sRes.u8()
				}
			} else if rl >= 2 {
				fillCM := func(rows []int) {
					if rawCM := sRes.bytes(len(rows) * rl); sRes.err == nil {
						for ci, col := range remCols {
							base, cu := ci*len(rows), uint32(col)
							for ri, idx := range rows {
								accData[accOff[idx]+cu] = rawCM[base+ri]
							}
						}
					}
				}
				if nTpl == 0 {
					fillCM(idxs)
				} else if dictRaw, tidBytes := sTD.bytes(nTpl*rl), sTID.bytes(len(idxs)); sTD.err == nil && sTID.err == nil {
					missIdxs := ds.missIdxs[:0]
					for ri, idx := range idxs {
						if b := tidBytes[ri]; b == 0 {
							missIdxs = append(missIdxs, idx)
						} else if tid := int(b); tid > nTpl {
							sTID.err = fmt.Errorf("solpack: rawAcc tid %d > %d", tid, nTpl)
							break
						} else {
							row, o := dictRaw[(tid-1)*rl:tid*rl], accOff[idx]
							for ci, col := range remCols {
								accData[o+uint32(col)] = row[ci]
							}
						}
					}
					ds.missIdxs = missIdxs
					if len(missIdxs) > 0 && sTID.err == nil {
						fillCM(missIdxs)
					}
				}
			}
			last := ds.last
			for _, ks := range ds.kSpecs {
				allRepH, ksrc, kcol := sMeta.u8() != 0, uint32(ks.src), uint32(ks.col)
				clear(last)
				for _, idx := range idxs {
					tx := &out.Txs[refs[idx].txIdx]
					aks, o := out.AKs[tx.AKStart:tx.AKStart+uint32(tx.AKCount)], accOff[idx]
					ka := accData[o+ksrc]
					if ka == 0xFF || int(ka) >= len(aks) {
						accData[o+kcol] = sRes.u8()
						continue
					}
					kg := aks[ka].PK
					if prevG, seen := last[kg]; !seen || (!allRepH && sMiss.u8() != 0) {
						va := sRes.u8()
						accData[o+kcol] = va
						if va != 0xFF && int(va) < len(aks) {
							last[kg] = aks[va].PK
						}
					} else {
						exp, _ := findInTxAKs(aks, prevG)
						accData[o+kcol] = uint8(exp)
					}
				}
			}
			if err := rdFirstErr(sMeta.err, sMiss.err, sTD.err, sTID.err, sRes.err); err != nil {
				firstErr.CompareAndSwap(nil, &err)
			}
		})
		if ep := firstErr.Load(); ep != nil {
			return RawAccCSR{}, *ep
		}
	}

	out.RawAccGIDs = make([]uint32, totalAccs)
	fillRange := func(lo, hi int, ext *binScanner) error {
		for i := lo; i < hi; i++ {
			ref, l := &refs[i], itemLens[i]
			ins := &out.Instrs[ref.insIdx]
			ins.AuxStart, ins.AuxCount = accOff[i], l
			if l == 0 {
				continue
			}
			tx := &out.Txs[ref.txIdx]
			aks, dst := out.AKs[tx.AKStart:tx.AKStart+uint32(tx.AKCount)], out.RawAccGIDs[ins.AuxStart:ins.AuxStart+uint32(l)]
			for k, a := range accData[accOff[i] : accOff[i]+uint32(l)] {
				if a != 0xFF {
					if int(a) >= len(aks) {
						return fmt.Errorf("solpack: rawAcc idx %d out of range (%d)", a, len(aks))
					}
					dst[k] = aks[a].PK
				} else if ext != nil {
					dst[k] = uint32(ext.uvarint())
				} else {
					return fmt.Errorf("solpack: unexpected 0xFF rawAcc idx without ext stream")
				}
			}
		}
		return nil
	}
	if len(subs[7]) == 0 {
		runPar(len(refs), workers, func(lo, hi int) {
			if firstErr.Load() == nil {
				if err := fillRange(lo, hi, nil); err != nil {
					firstErr.CompareAndSwap(nil, &err)
				}
			}
		})
		if ep := firstErr.Load(); ep != nil {
			return RawAccCSR{}, *ep
		}
		return csr, nil
	}
	if err := fillRange(0, len(refs), &sExt); err != nil {
		return RawAccCSR{}, err
	}
	return csr, sExt.err
}
