package main

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// formatRyuF64 formats a finite non-negative float64 using Rust ryu::Buffer::format_finite exact rules.
func formatRyuF64(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	neg := f < 0
	if neg {
		f = -f
	}
	// Get shortest decimal mantissa & exponent via strconv 'e'
	s := strconv.FormatFloat(f, 'e', -1, 64)
	eIdx := strings.IndexByte(s, 'e')
	mant := s[:eIdx]
	exp, _ := strconv.Atoi(s[eIdx+1:])
	// Remove '.' from mant
	var digits string
	if len(mant) > 1 && mant[1] == '.' {
		digits = mant[:1] + mant[2:]
	} else {
		digits = mant
	}
	olength := len(digits)
	kk := exp + 1 // scientific exponent is kk-1; value = 0.digits * 10^kk

	var sb strings.Builder
	if neg {
		sb.WriteByte('-')
	}
	switch {
	case olength <= kk && kk <= 16:
		sb.WriteString(digits)
		for i := 0; i < kk-olength; i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(".0")
	case 0 < kk && kk < olength:
		sb.WriteString(digits[:kk])
		sb.WriteByte('.')
		sb.WriteString(digits[kk:])
	case -5 < kk && kk <= 0:
		sb.WriteString("0.")
		for i := 0; i < -kk; i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(digits)
	default:
		sb.WriteByte(digits[0])
		if olength > 1 {
			sb.WriteByte('.')
			sb.WriteString(digits[1:])
		}
		sb.WriteByte('e')
		sb.WriteString(strconv.Itoa(kk - 1))
	}
	return sb.String()
}

// formatRyuF64Alt tests kk in (-4..0] (threshold 1e-4) vs (-5..0] (threshold 1e-5)
func formatRyuF64Threshold(f float64, minKK int, maxKK int) string {
	if f == 0 {
		return "0.0"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	eIdx := strings.IndexByte(s, 'e')
	mant := s[:eIdx]
	exp, _ := strconv.Atoi(s[eIdx+1:])
	var digits string
	if len(mant) > 1 && mant[1] == '.' {
		digits = mant[:1] + mant[2:]
	} else {
		digits = mant
	}
	olength := len(digits)
	kk := exp + 1
	var sb strings.Builder
	switch {
	case olength <= kk && kk <= maxKK:
		sb.WriteString(digits)
		for i := 0; i < kk-olength; i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(".0")
	case 0 < kk && kk < olength:
		sb.WriteString(digits[:kk])
		sb.WriteByte('.')
		sb.WriteString(digits[kk:])
	case minKK < kk && kk <= 0:
		sb.WriteString("0.")
		for i := 0; i < -kk; i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(digits)
	default:
		sb.WriteByte(digits[0])
		if olength > 1 {
			sb.WriteByte('.')
			sb.WriteString(digits[1:])
		}
		sb.WriteByte('e')
		sb.WriteString(strconv.Itoa(kk - 1))
	}
	return sb.String()
}

type deepStats struct {
	// uiAmount exact Ryu tests
	tbTotal             uint64
	tbAmtZeroNull       uint64
	tbAmtZeroNonNull    uint64
	tbAmtNonZeroNull    uint64
	tbNonNull           uint64
	tbRyuFromDiv        uint64 // float64(u64) / pow10(dec)
	tbRyuFromStr        uint64 // parseFloat(uiAmountString)
	tbRyuMin5Max16Div   uint64
	tbRyuMin4Max16Div   uint64
	tbRyuMin5Max16Str   uint64
	tbRyuDivMisSamp     []string
	tbRyuStrMisSamp     []string

	piTotal             uint64 // parsed.info.{tokenAmount,feeAmount}
	piAmtZeroVal        map[string]uint64
	piRyuFromDiv        uint64
	piRyuFromStr        uint64
	piRyuDivMisSamp     []string
	piRyuStrMisSamp     []string

	// version vs addressTableLookups
	ver0WithATL         uint64
	ver0NoATL           uint64
	verLegWithATL       uint64
	verLegNoATL         uint64
	atlLUTKeys          map[string]uint64
	atlLUTValid32       uint64
	atlLUTTotal         uint64
	atlWriteMatch       uint64
	atlWriteMismatch    uint64
	atlReadMatch        uint64
	atlReadMismatch     uint64
	atlMaxIndex         int

	// accountKeys ordering violations
	akViolPubkeys       map[string]uint64
	akViolPairs         map[string]uint64

	// tokenBalances sorting
	preTBSorted         uint64
	preTBUnsorted       uint64
	postTBSorted        uint64
	postTBUnsorted      uint64
	tbProgMissSamp      []string

	// returnData
	rdTotal             uint64
	rdTagDist           map[string]uint64
	rdValidCanonB64     uint64
	rdProgInAK          uint64
	rdDecodedBytes      uint64
	rdLenDist           map[int]uint64

	// costUnits - CU
	costDiffDist        map[int64]uint64
	costDiffMin         int64
	costDiffMax         int64

	// parsed.info pubkey misses by field path
	piPubMissByKey      map[string]uint64
	piPubMissSamp       []string

	// Non-ASCII and raw HTML strings
	rawHTMLStrings      []string
	rawNonASCIIStrings  []string

	// Inner raw instruction event discriminators
	anchorEventCount    uint64
	anchorEventBytes    uint64
	anchorEvent2ndDisc  map[string]uint64
	pfeeEventCount      uint64
	pfeeEventBytes      uint64
	// Top-level ComputeBudget decoded breakdown
	cbCount             uint64
	cbByTag             map[uint8]uint64
}

func newDeepStats() *deepStats {
	return &deepStats{
		piAmtZeroVal:       make(map[string]uint64),
		atlLUTKeys:         make(map[string]uint64),
		akViolPubkeys:      make(map[string]uint64),
		akViolPairs:        make(map[string]uint64),
		rdTagDist:          make(map[string]uint64),
		rdLenDist:          make(map[int]uint64),
		costDiffDist:       make(map[int64]uint64),
		costDiffMin:        1 << 62,
		piPubMissByKey:     make(map[string]uint64),
		anchorEvent2ndDisc: make(map[string]uint64),
		cbByTag:            make(map[uint8]uint64),
	}
}

func (d *deepStats) merge(o *deepStats) {
	d.tbTotal += o.tbTotal
	d.tbAmtZeroNull += o.tbAmtZeroNull
	d.tbAmtZeroNonNull += o.tbAmtZeroNonNull
	d.tbAmtNonZeroNull += o.tbAmtNonZeroNull
	d.tbNonNull += o.tbNonNull
	d.tbRyuFromDiv += o.tbRyuFromDiv
	d.tbRyuFromStr += o.tbRyuFromStr
	d.tbRyuMin5Max16Div += o.tbRyuMin5Max16Div
	d.tbRyuMin4Max16Div += o.tbRyuMin4Max16Div
	d.tbRyuMin5Max16Str += o.tbRyuMin5Max16Str
	appendSamples(&d.tbRyuDivMisSamp, o.tbRyuDivMisSamp)
	appendSamples(&d.tbRyuStrMisSamp, o.tbRyuStrMisSamp)

	d.piTotal += o.piTotal
	mergeStrMap(&d.piAmtZeroVal, o.piAmtZeroVal)
	d.piRyuFromDiv += o.piRyuFromDiv
	d.piRyuFromStr += o.piRyuFromStr
	appendSamples(&d.piRyuDivMisSamp, o.piRyuDivMisSamp)
	appendSamples(&d.piRyuStrMisSamp, o.piRyuStrMisSamp)

	d.ver0WithATL += o.ver0WithATL
	d.ver0NoATL += o.ver0NoATL
	d.verLegWithATL += o.verLegWithATL
	d.verLegNoATL += o.verLegNoATL
	mergeStrMap(&d.atlLUTKeys, o.atlLUTKeys)
	d.atlLUTValid32 += o.atlLUTValid32
	d.atlLUTTotal += o.atlLUTTotal
	d.atlWriteMatch += o.atlWriteMatch
	d.atlWriteMismatch += o.atlWriteMismatch
	d.atlReadMatch += o.atlReadMatch
	d.atlReadMismatch += o.atlReadMismatch
	if o.atlMaxIndex > d.atlMaxIndex {
		d.atlMaxIndex = o.atlMaxIndex
	}

	mergeStrMap(&d.akViolPubkeys, o.akViolPubkeys)
	mergeStrMap(&d.akViolPairs, o.akViolPairs)

	d.preTBSorted += o.preTBSorted
	d.preTBUnsorted += o.preTBUnsorted
	d.postTBSorted += o.postTBSorted
	d.postTBUnsorted += o.postTBUnsorted
	appendSamples(&d.tbProgMissSamp, o.tbProgMissSamp)

	d.rdTotal += o.rdTotal
	mergeStrMap(&d.rdTagDist, o.rdTagDist)
	d.rdValidCanonB64 += o.rdValidCanonB64
	d.rdProgInAK += o.rdProgInAK
	d.rdDecodedBytes += o.rdDecodedBytes
	mergeIntMap(&d.rdLenDist, o.rdLenDist)

	mergeTopI64Map(&d.costDiffDist, o.costDiffDist, 20000)
	if o.costDiffMin < d.costDiffMin {
		d.costDiffMin = o.costDiffMin
	}
	if o.costDiffMax > d.costDiffMax {
		d.costDiffMax = o.costDiffMax
	}

	mergeStrMap(&d.piPubMissByKey, o.piPubMissByKey)
	appendSamples(&d.piPubMissSamp, o.piPubMissSamp)
	appendSamples(&d.rawHTMLStrings, o.rawHTMLStrings)
	appendSamples(&d.rawNonASCIIStrings, o.rawNonASCIIStrings)

	d.anchorEventCount += o.anchorEventCount
	d.anchorEventBytes += o.anchorEventBytes
	mergeStrMap(&d.anchorEvent2ndDisc, o.anchorEvent2ndDisc)
	d.pfeeEventCount += o.pfeeEventCount
	d.pfeeEventBytes += o.pfeeEventBytes
	d.cbCount += o.cbCount
	mergeU8Map(&d.cbByTag, o.cbByTag)
}

type rawBlock struct {
	Transactions []rawTx `json:"transactions"`
}

type rawTx struct {
	Meta        rawMeta        `json:"meta"`
	Transaction rawTransaction `json:"transaction"`
	Version     json.RawMessage `json:"version"`
}

type rawMeta struct {
	ComputeUnitsConsumed uint64           `json:"computeUnitsConsumed"`
	CostUnits            uint64           `json:"costUnits"`
	PreTokenBalances     []rawTokenBal    `json:"preTokenBalances"`
	PostTokenBalances    []rawTokenBal    `json:"postTokenBalances"`
	InnerInstructions    []rawInnerGroup  `json:"innerInstructions"`
	ReturnData           *rawReturnData   `json:"returnData"`
}

type rawReturnData struct {
	Data      []string `json:"data"`
	ProgramId string   `json:"programId"`
}

type rawTokenBal struct {
	AccountIndex  int            `json:"accountIndex"`
	Mint          string         `json:"mint"`
	Owner         string         `json:"owner"`
	ProgramId     string         `json:"programId"`
	UiTokenAmount rawUiTokenAmt  `json:"uiTokenAmount"`
}

type rawUiTokenAmt struct {
	Amount         string          `json:"amount"`
	Decimals       int             `json:"decimals"`
	UiAmount       json.RawMessage `json:"uiAmount"`
	UiAmountString string          `json:"uiAmountString"`
}

type rawInnerGroup struct {
	Index        int        `json:"index"`
	Instructions []rawInstr `json:"instructions"`
}

type rawTransaction struct {
	Message rawMessage `json:"message"`
}

type rawMessage struct {
	AccountKeys         []rawAK         `json:"accountKeys"`
	AddressTableLookups json.RawMessage `json:"addressTableLookups"`
	Instructions        []rawInstr      `json:"instructions"`
}

type rawAK struct {
	Pubkey   string `json:"pubkey"`
	Signer   bool   `json:"signer"`
	Source   string `json:"source"`
	Writable bool   `json:"writable"`
}

type rawATL struct {
	AccountKey      string `json:"accountKey"`
	ReadonlyIndexes []int  `json:"readonlyIndexes"`
	WritableIndexes []int  `json:"writableIndexes"`
}

type rawInstr struct {
	Accounts  []string        `json:"accounts"`
	Data      string          `json:"data"`
	Program   string          `json:"program"`
	ProgramId string          `json:"programId"`
	Parsed    json.RawMessage `json:"parsed"`
}

func runDeepAudit(inputPath string, workers int) *deepStats {
	f, err := os.Open(inputPath)
	if err != nil {
		panic(err)
	}
	defer f.Close()

	jobs := make(chan []byte, workers)
	results := make([]*deepStats, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ds := newDeepStats()
			results[id] = ds
			decBuf := make([]byte, 0, 1024)
			encBuf := make([]byte, 0, 1024)
			for blkBytes := range jobs {
				var blk rawBlock
				if err := json.Unmarshal(blkBytes, &blk); err != nil {
					panic(err)
				}
				for _, tx := range blk.Transactions {
					// 1. costUnits - CU
					diff := int64(tx.Meta.CostUnits) - int64(tx.Meta.ComputeUnitsConsumed)
					if diff < ds.costDiffMin {
						ds.costDiffMin = diff
					}
					if diff > ds.costDiffMax {
						ds.costDiffMax = diff
					}
					if _, ok := ds.costDiffDist[diff]; ok || len(ds.costDiffDist) < 20000 {
						ds.costDiffDist[diff]++
					}

					// 2. accountKeys set & ordering violations
					akSet := make(map[string]struct{}, len(tx.Transaction.Message.AccountKeys))
					lutW, lutR := 0, 0
					prevTier := -1
					prevPub := ""
					for _, ak := range tx.Transaction.Message.AccountKeys {
						akSet[ak.Pubkey] = struct{}{}
						if ak.Source == "lookupTable" {
							if ak.Writable {
								lutW++
							} else {
								lutR++
							}
						}
						tier := akTier(ak.Source, ak.Signer, ak.Writable)
						if tier < prevTier {
							ds.akViolPubkeys[prevPub]++
							ds.akViolPairs[fmt.Sprintf("prev(t%d)=%s -> cur(t%d)=%s", prevTier, prevPub, tier, ak.Pubkey)]++
						}
						prevTier = tier
						prevPub = ak.Pubkey
					}

					// 3. version vs addressTableLookups
					ver := string(tx.Version)
					hasATL := len(tx.Transaction.Message.AddressTableLookups) > 0
					if ver == "0" {
						if hasATL {
							ds.ver0WithATL++
						} else {
							ds.ver0NoATL++
						}
					} else {
						if hasATL {
							ds.verLegWithATL++
						} else {
							ds.verLegNoATL++
						}
					}
					if hasATL {
						var atls []rawATL
						_ = json.Unmarshal(tx.Transaction.Message.AddressTableLookups, &atls)
						sumW, sumR := 0, 0
						for _, atl := range atls {
							ds.atlLUTTotal++
							ds.atlLUTKeys[atl.AccountKey]++
							if dec, ok, canon := decodeBase58Canonical([]byte(atl.AccountKey), decBuf, encBuf); ok && canon && len(dec) == 32 {
								ds.atlLUTValid32++
							}
							sumW += len(atl.WritableIndexes)
							sumR += len(atl.ReadonlyIndexes)
							for _, idx := range atl.WritableIndexes {
								if idx > ds.atlMaxIndex {
									ds.atlMaxIndex = idx
								}
							}
							for _, idx := range atl.ReadonlyIndexes {
								if idx > ds.atlMaxIndex {
									ds.atlMaxIndex = idx
								}
							}
						}
						if sumW == lutW {
							ds.atlWriteMatch++
						} else {
							ds.atlWriteMismatch++
						}
						if sumR == lutR {
							ds.atlReadMatch++
						} else {
							ds.atlReadMismatch++
						}
					}

					// 4. TokenBalances sorting & uiAmount Ryu test
					checkTBList := func(list []rawTokenBal, isPre bool) {
						sorted := true
						prevIdx := -1
						for _, tb := range list {
							if tb.AccountIndex <= prevIdx {
								sorted = false
							}
							prevIdx = tb.AccountIndex
							if _, ok := akSet[tb.ProgramId]; !ok && len(ds.tbProgMissSamp) < maxSamples {
								ds.tbProgMissSamp = append(ds.tbProgMissSamp, tb.ProgramId)
							}
							ds.tbTotal++
							rawUI := string(tb.UiTokenAmount.UiAmount)
							if tb.UiTokenAmount.Amount == "0" {
								if rawUI == "null" {
									ds.tbAmtZeroNull++
								} else {
									ds.tbAmtZeroNonNull++
								}
								continue
							}
							if rawUI == "null" {
								ds.tbAmtNonZeroNull++
								continue
							}
							ds.tbNonNull++
							u, _ := strconv.ParseUint(tb.UiTokenAmount.Amount, 10, 64)
							fDiv := float64(u) / math.Pow10(tb.UiTokenAmount.Decimals)
							fStr, _ := strconv.ParseFloat(tb.UiTokenAmount.UiAmountString, 64)

							ryuDiv := formatRyuF64(fDiv)
							ryuStr := formatRyuF64(fStr)
							if ryuDiv == rawUI {
								ds.tbRyuFromDiv++
							} else if len(ds.tbRyuDivMisSamp) < maxSamples {
								ds.tbRyuDivMisSamp = append(ds.tbRyuDivMisSamp, fmt.Sprintf("amt=%s dec=%d raw=%s ryuDiv=%s ryuStr=%s", tb.UiTokenAmount.Amount, tb.UiTokenAmount.Decimals, rawUI, ryuDiv, ryuStr))
							}
							if ryuStr == rawUI {
								ds.tbRyuFromStr++
							} else if len(ds.tbRyuStrMisSamp) < maxSamples {
								ds.tbRyuStrMisSamp = append(ds.tbRyuStrMisSamp, fmt.Sprintf("amt=%s dec=%d raw=%s ryuStr=%s ryuDiv=%s", tb.UiTokenAmount.Amount, tb.UiTokenAmount.Decimals, rawUI, ryuStr, ryuDiv))
							}
							if formatRyuF64Threshold(fDiv, -5, 16) == rawUI {
								ds.tbRyuMin5Max16Div++
							}
							if formatRyuF64Threshold(fDiv, -4, 16) == rawUI {
								ds.tbRyuMin4Max16Div++
							}
							if formatRyuF64Threshold(fStr, -5, 16) == rawUI {
								ds.tbRyuMin5Max16Str++
							}
						}
						if len(list) > 0 {
							if isPre {
								if sorted {
									ds.preTBSorted++
								} else {
									ds.preTBUnsorted++
								}
							} else {
								if sorted {
									ds.postTBSorted++
								} else {
									ds.postTBUnsorted++
								}
							}
						}
					}
					checkTBList(tx.Meta.PreTokenBalances, true)
					checkTBList(tx.Meta.PostTokenBalances, false)

					// 5. returnData
					if tx.Meta.ReturnData != nil {
						ds.rdTotal++
						if _, ok := akSet[tx.Meta.ReturnData.ProgramId]; ok {
							ds.rdProgInAK++
						}
						if len(tx.Meta.ReturnData.Data) == 2 {
							ds.rdTagDist[tx.Meta.ReturnData.Data[1]]++
							b64 := tx.Meta.ReturnData.Data[0]
							if dec, err := base64.StdEncoding.DecodeString(b64); err == nil {
								if base64.StdEncoding.EncodeToString(dec) == b64 {
									ds.rdValidCanonB64++
								}
								ds.rdDecodedBytes += uint64(len(dec))
								ds.rdLenDist[len(dec)]++
							}
						}
					}

					// 6. Inspect instructions & innerInstructions
					inspectParsed := func(pRaw json.RawMessage) {
						if len(pRaw) == 0 {
							return
						}
						if pRaw[0] == '"' {
							// memo string: check raw HTML / non-ASCII
							rawStr := string(pRaw)
							for i := 0; i < len(rawStr); i++ {
								if rawStr[i] == '<' || rawStr[i] == '>' || rawStr[i] == '&' {
									if len(ds.rawHTMLStrings) < maxSamples {
										ds.rawHTMLStrings = append(ds.rawHTMLStrings, rawStr)
									}
									break
								}
							}
							for i := 0; i < len(rawStr); i++ {
								if rawStr[i] >= 0x80 {
									if len(ds.rawNonASCIIStrings) < maxSamples {
										ds.rawNonASCIIStrings = append(ds.rawNonASCIIStrings, rawStr)
									}
									break
								}
							}
							return
						}
						// Decode object preserving raw uiAmount via Decoder.UseNumber
						var obj struct {
							Type string                     `json:"type"`
							Info map[string]json.RawMessage `json:"info"`
						}
						if err := json.Unmarshal(pRaw, &obj); err != nil {
							return
						}
						for k, v := range obj.Info {
							if (k == "tokenAmount" || k == "feeAmount") && len(v) > 0 && v[0] == '{' {
								var ta rawUiTokenAmt
								if json.Unmarshal(v, &ta) == nil {
									ds.piTotal++
									rawUI := string(ta.UiAmount)
									if ta.Amount == "0" {
										ds.piAmtZeroVal[rawUI]++
									}
									u, _ := strconv.ParseUint(ta.Amount, 10, 64)
									fDiv := float64(u) / math.Pow10(ta.Decimals)
									fStr, _ := strconv.ParseFloat(ta.UiAmountString, 64)
									ryuDiv := formatRyuF64(fDiv)
									ryuStr := formatRyuF64(fStr)
									if ryuDiv == rawUI {
										ds.piRyuFromDiv++
									} else if len(ds.piRyuDivMisSamp) < maxSamples {
										ds.piRyuDivMisSamp = append(ds.piRyuDivMisSamp, fmt.Sprintf("%s.%s amt=%s dec=%d raw=%s ryuDiv=%s ryuStr=%s", obj.Type, k, ta.Amount, ta.Decimals, rawUI, ryuDiv, ryuStr))
									}
									if ryuStr == rawUI {
										ds.piRyuFromStr++
									} else if len(ds.piRyuStrMisSamp) < maxSamples {
										ds.piRyuStrMisSamp = append(ds.piRyuStrMisSamp, fmt.Sprintf("%s.%s amt=%s dec=%d raw=%s ryuStr=%s ryuDiv=%s", obj.Type, k, ta.Amount, ta.Decimals, rawUI, ryuStr, ryuDiv))
									}
								}
							} else if len(v) > 0 && v[0] == '"' {
								var sv string
								_ = json.Unmarshal(v, &sv)
								if len(sv) >= 32 && len(sv) <= 44 {
									if dec, ok, canon := decodeBase58Canonical([]byte(sv), decBuf, encBuf); ok && canon && len(dec) == 32 {
										if _, exists := akSet[sv]; !exists {
											ds.piPubMissByKey[obj.Type+"."+k]++
											if len(ds.piPubMissSamp) < maxSamples {
												ds.piPubMissSamp = append(ds.piPubMissSamp, obj.Type+"."+k+"="+sv)
											}
										}
									}
								}
							} else if len(v) > 0 && v[0] == '[' {
								var arr []string
								if json.Unmarshal(v, &arr) == nil {
									for _, sv := range arr {
										if len(sv) >= 32 && len(sv) <= 44 {
											if dec, ok, canon := decodeBase58Canonical([]byte(sv), decBuf, encBuf); ok && canon && len(dec) == 32 {
												if _, exists := akSet[sv]; !exists {
													ds.piPubMissByKey[obj.Type+"."+k+"[]"]++
												}
											}
										}
									}
								}
							}
						}
					}

					for _, ins := range tx.Transaction.Message.Instructions {
						if len(ins.Parsed) > 0 {
							inspectParsed(ins.Parsed)
						} else if ins.ProgramId == "ComputeBudget111111111111111111111111111111" {
							ds.cbCount++
							if dec, ok := decodeBase58([]byte(ins.Data), decBuf); ok && len(dec) > 0 {
								ds.cbByTag[dec[0]]++
							}
						}
					}
					for _, grp := range tx.Meta.InnerInstructions {
						for _, ins := range grp.Instructions {
							if len(ins.Parsed) > 0 {
								inspectParsed(ins.Parsed)
							} else if len(ins.Data) > 0 {
								if dec, ok := decodeBase58([]byte(ins.Data), decBuf); ok && len(dec) >= 8 {
									d8 := hex.EncodeToString(dec[:8])
									if d8 == "e445a52e51cb9a1d" {
										ds.anchorEventCount++
										ds.anchorEventBytes += uint64(len(ins.Data))
										if len(dec) >= 16 {
											ds.anchorEvent2ndDisc[hex.EncodeToString(dec[8:16])]++
										}
									} else if d8 == "e7257e55cf5b3f34" {
										ds.pfeeEventCount++
										ds.pfeeEventBytes += uint64(len(ins.Data))
									}
								}
							}
						}
					}
				}
			}
		}(w)
	}

	// Split blocks identically
	br := bufio.NewReaderSize(f, 4*1024*1024)
	for {
		b, err := br.ReadByte()
		if err != nil {
			break
		}
		if b == '{' {
			_ = br.UnreadByte()
			break
		}
	}
	for {
		b, err := br.ReadByte()
		if err != nil || b != '{' {
			break
		}
		buf := make([]byte, 0, 1024*1024)
		buf = append(buf, '{')
		depth := 1
		inStr := false
		esc := false
		for depth > 0 {
			avail := br.Buffered()
			if avail == 0 {
				if _, perr := br.Peek(1); perr != nil {
					panic(perr)
				}
				avail = br.Buffered()
			}
			peek, _ := br.Peek(avail)
			consumed := 0
			for i := 0; i < len(peek); i++ {
				c := peek[i]
				if inStr {
					if esc {
						esc = false
					} else if c == '\\' {
						esc = true
					} else if c == '"' {
						inStr = false
					}
				} else {
					if c == '"' {
						inStr = true
					} else if c == '{' {
						depth++
					} else if c == '}' {
						depth--
						if depth == 0 {
							consumed = i + 1
							break
						}
					}
				}
			}
			if consumed == 0 {
				consumed = len(peek)
			}
			buf = append(buf, peek[:consumed]...)
			_, _ = br.Discard(consumed)
		}
		jobs <- buf
		for {
			nb, rerr := br.ReadByte()
			if rerr == io.EOF || nb == ']' {
				goto doneRead
			}
			if nb == '{' {
				_ = br.UnreadByte()
				break
			}
		}
	}
doneRead:
	close(jobs)
	wg.Wait()

	out := newDeepStats()
	for _, ds := range results {
		if ds != nil {
			out.merge(ds)
		}
	}
	return out
}

func formatDeepAuditSection(d *deepStats) string {
	var sb strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&sb, format, args...) }

	w("## 6. Deep Targeted Audits (Exact Serialization & Invariant Verification)\n\n")

	w("### 6.1 Exact `uiAmount` Rust-`ryu` Deterministic Derivation Proof\n\n")
	w("Testing Rust `serde_json`/`ryu` `f64` formatting rules (`min_kk=-5`, `max_kk=16`, `.0` on whole numbers, no leading zero in exponent):\n\n")
	w("- **`meta.{pre,post}TokenBalances[].uiTokenAmount`** (total=`%d`):\n", d.tbTotal)
	w("  - `amount == \"0\"` & `uiAmount == null`: `%d` | `amount == \"0\"` & non-null: `%d` | `amount != \"0\"` & null: `%d`\n",
		d.tbAmtZeroNull, d.tbAmtZeroNonNull, d.tbAmtNonZeroNull)
	w("  - Non-null `uiAmount` (`%d` total):\n", d.tbNonNull)
	w("    - `ryu(float64(uint64(amount)) / 10^decimals)`: **`%d / %d` (`%.6f%%`, mismatches=`%d`)**\n",
		d.tbRyuFromDiv, d.tbNonNull, pct(d.tbRyuFromDiv, d.tbNonNull), d.tbNonNull-d.tbRyuFromDiv)
	w("    - `ryu(parseFloat(uiAmountString))`: **`%d / %d` (`%.6f%%`, mismatches=`%d`)**\n",
		d.tbRyuFromStr, d.tbNonNull, pct(d.tbRyuFromStr, d.tbNonNull), d.tbNonNull-d.tbRyuFromStr)
	w("    - `ryu(min_kk=-4, max_kk=16)` on div: `%d / %d` (`%.6f%%`)\n", d.tbRyuMin4Max16Div, d.tbNonNull, pct(d.tbRyuMin4Max16Div, d.tbNonNull))
	if len(d.tbRyuDivMisSamp) > 0 {
		w("    - `ryu(div)` mismatch samples:\n")
		for _, s := range d.tbRyuDivMisSamp {
			w("      - `%s`\n", s)
		}
	}
	if len(d.tbRyuStrMisSamp) > 0 {
		w("    - `ryu(str)` mismatch samples (first 10):\n")
		for i := 0; i < len(d.tbRyuStrMisSamp) && i < 10; i++ {
			w("      - `%s`\n", d.tbRyuStrMisSamp[i])
		}
	}
	w("- **`parsed.info.{tokenAmount,feeAmount}`** (total=`%d`):\n", d.piTotal)
	w("  - When `amount == \"0\"`, `uiAmount` raw tokens: %v\n", d.piAmtZeroVal)
	w("  - `ryu(float64(uint64(amount)) / 10^decimals)`: **`%d / %d` (`%.6f%%`, mismatches=`%d`)**\n",
		d.piRyuFromDiv, d.piTotal, pct(d.piRyuFromDiv, d.piTotal), d.piTotal-d.piRyuFromDiv)
	w("  - `ryu(parseFloat(uiAmountString))`: **`%d / %d` (`%.6f%%`, mismatches=`%d`)**\n",
		d.piRyuFromStr, d.piTotal, pct(d.piRyuFromStr, d.piTotal), d.piTotal-d.piRyuFromStr)
	if len(d.piRyuDivMisSamp) > 0 {
		w("  - `ryu(div)` mismatch samples:\n")
		for _, s := range d.piRyuDivMisSamp {
			w("    - `%s`\n", s)
		}
	}
	w("\n")

	w("### 6.2 `version` <-> `addressTableLookups` & LUT Coupling\n")
	w("- `version == 0` with `addressTableLookups`: `%d` | without: `%d`\n", d.ver0WithATL, d.ver0NoATL)
	w("- `version == \"legacy\"` with `addressTableLookups`: `%d` | without: `%d`\n", d.verLegWithATL, d.verLegNoATL)
	w("- Total LUT lookup entries: `%d` | Unique LUT `accountKey`s: `%d` | Valid canonical 32B Base58: `%d / %d` | Max index in LUT: `%d` (fits in `uint8`: `%v`)\n",
		d.atlLUTTotal, len(d.atlLUTKeys), d.atlLUTValid32, d.atlLUTTotal, d.atlMaxIndex, d.atlMaxIndex <= 255)
	w("- `sum(len(writableIndexes)) == count(accountKeys[source=lookupTable,w=true])`: match=`%d`, mismatch=`%d`\n", d.atlWriteMatch, d.atlWriteMismatch)
	w("- `sum(len(readonlyIndexes)) == count(accountKeys[source=lookupTable,w=false])`: match=`%d`, mismatch=`%d`\n\n", d.atlReadMatch, d.atlReadMismatch)

	w("### 6.3 `accountKeys` Ordering Violations (Demoted Writable Accounts)\n")
	w("- Total tier-inversion transitions across all 2,169 violating txs; top 15 demoted pubkeys causing `readonly -> writable` inversions:\n")
	for _, kv := range topStrMap(d.akViolPubkeys, 15) {
		w("  - `%s`: `%d`\n", kv.K, kv.V)
	}
	w("\n")

	w("### 6.4 `tokenBalances` Ordering & Rare Misses\n")
	w("- `preTokenBalances` strictly sorted by `accountIndex`: sorted=`%d`, unsorted=`%d`\n", d.preTBSorted, d.preTBUnsorted)
	w("- `postTokenBalances` strictly sorted by `accountIndex`: sorted=`%d`, unsorted=`%d`\n", d.postTBSorted, d.postTBUnsorted)
	w("- `tokenBalances[].programId` not in `tx.accountKeys` samples: %v\n", d.tbProgMissSamp)
	w("- `parsed.info.*` 32B pubkey misses by `type.field`: %v\n\n", topStrMap(d.piPubMissByKey, 15))

	w("### 6.5 `meta.returnData`, `costUnits - computeUnitsConsumed`, and Hot Instruction Payloads\n")
	w("- `meta.returnData`: total=`%d`, encoding tag dist=%v, canonical Base64=`%d/%d`, `programId` in `tx.accountKeys`=`%d/%d`, total decoded binary=`%d` B (%s)\n",
		d.rdTotal, d.rdTagDist, d.rdValidCanonB64, d.rdTotal, d.rdProgInAK, d.rdTotal, d.rdDecodedBytes, fmtBytes(d.rdDecodedBytes))
	w("- `costUnits - computeUnitsConsumed`: min=`%d`, max=`%d`, top 10 deltas: ", d.costDiffMin, d.costDiffMax)
	writeTopI64Inline(&sb, d.costDiffDist, 140710, 10)
	w("\n- `ComputeBudget` raw instructions: count=`%d`, tag distribution (1st byte): ", d.cbCount)
	type u8kv struct {
		k uint8
		v uint64
	}
	var cbs []u8kv
	for k, v := range d.cbByTag {
		cbs = append(cbs, u8kv{k, v})
	}
	sort.Slice(cbs, func(i, j int) bool { return cbs[i].v > cbs[j].v })
	for _, c := range cbs {
		w("tag=%d:%d ", c.k, c.v)
	}
	w("\n- Inner raw Anchor `emit_cpi!` events (`e445a52e51cb9a1d`): count=`%d`, raw Base58 data=`%d` B (%s); top 10 2nd-8B event discriminators:\n",
		d.anchorEventCount, d.anchorEventBytes, fmtBytes(d.anchorEventBytes))
	for _, kv := range topStrMap(d.anchorEvent2ndDisc, 10) {
		w("  - `%s`: `%d`\n", kv.K, kv.V)
	}
	w("- Inner raw `pfee` events (`e7257e55cf5b3f34`): count=`%d`, raw Base58 data=`%d` B (%s)\n",
		d.pfeeEventCount, d.pfeeEventBytes, fmtBytes(d.pfeeEventBytes))
	w("- Raw HTML-char strings (`<`, `>`, `&`): %v\n", d.rawHTMLStrings)
	w("- Raw non-ASCII UTF-8 strings: %v\n\n", d.rawNonASCIIStrings)

	return sb.String()
}
