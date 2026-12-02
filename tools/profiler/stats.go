package main

import (
	"fmt"
	"sort"
)

const maxSamples = 20

type PathStats struct {
	TotalCount       uint64
	ObjectCount      uint64
	ArrayCount       uint64
	StringCount      uint64
	IntCount         uint64
	FloatCount       uint64
	BoolCount        uint64
	NullCount        uint64
	EmptyArrayCount  uint64
	EmptyObjectCount uint64
	EmptyStringCount uint64
	KeyOrderViol     uint64
	KeyOrderSample   string
	DupKeyCount      uint64
	DupKeySample     string
	KeySets          map[string]uint64
}

func (p *PathStats) merge(o *PathStats) {
	p.TotalCount += o.TotalCount
	p.ObjectCount += o.ObjectCount
	p.ArrayCount += o.ArrayCount
	p.StringCount += o.StringCount
	p.IntCount += o.IntCount
	p.FloatCount += o.FloatCount
	p.BoolCount += o.BoolCount
	p.NullCount += o.NullCount
	p.EmptyArrayCount += o.EmptyArrayCount
	p.EmptyObjectCount += o.EmptyObjectCount
	p.EmptyStringCount += o.EmptyStringCount
	p.KeyOrderViol += o.KeyOrderViol
	if p.KeyOrderSample == "" && o.KeyOrderSample != "" {
		p.KeyOrderSample = o.KeyOrderSample
	}
	p.DupKeyCount += o.DupKeyCount
	if p.DupKeySample == "" && o.DupKeySample != "" {
		p.DupKeySample = o.DupKeySample
	}
	if len(o.KeySets) > 0 {
		if p.KeySets == nil {
			p.KeySets = make(map[string]uint64, len(o.KeySets))
		}
		for k, v := range o.KeySets {
			if len(p.KeySets) < 200 || p.KeySets[k] > 0 {
				p.KeySets[k] += v
			}
		}
	}
}

type TokenByteStats struct {
	KeyTokens          uint64 // "key":
	Punctuation        uint64 // { } [ ] ,
	Whitespace         uint64 // unquoted space/tab/cr/lf inside block
	ValueQuotes        uint64 // opening & closing " of string values
	StringValueContent uint64 // bytes inside string values
	NumberValueBytes   uint64
	BoolNullValueBytes uint64
}

func (t *TokenByteStats) add(o TokenByteStats) {
	t.KeyTokens += o.KeyTokens
	t.Punctuation += o.Punctuation
	t.Whitespace += o.Whitespace
	t.ValueQuotes += o.ValueQuotes
	t.StringValueContent += o.StringValueContent
	t.NumberValueBytes += o.NumberValueBytes
	t.BoolNullValueBytes += o.BoolNullValueBytes
}

func (t TokenByteStats) Total() uint64 {
	return t.KeyTokens + t.Punctuation + t.Whitespace + t.ValueQuotes + t.StringValueContent + t.NumberValueBytes + t.BoolNullValueBytes
}

type SemanticBytes struct {
	BlockShellAndHeader    uint64
	BlockRewards           uint64
	BlockOther             uint64
	TxShell                uint64
	TxVersion              uint64
	MetaComputeUnits       uint64
	MetaCostUnits          uint64
	MetaFee                uint64
	MetaErr                uint64
	MetaStatus             uint64
	MetaRewards            uint64
	MetaLogMessages        uint64
	MetaLoadedAddresses    uint64
	MetaReturnData         uint64
	MetaPreBalances        uint64
	MetaPostBalances       uint64
	MetaPreTokenBalances   uint64
	MetaPostTokenBalances  uint64
	MetaInnerInstructions  uint64
	MetaOther              uint64
	TxSignatures           uint64
	MsgAccountKeys         uint64
	MsgInstructions        uint64
	MsgRecentBlockhash     uint64
	MsgAddressTableLookups uint64
	MsgHeader              uint64
	MsgOther               uint64
	TxOther                uint64
}

func (s *SemanticBytes) add(o SemanticBytes) {
	s.BlockShellAndHeader += o.BlockShellAndHeader
	s.BlockRewards += o.BlockRewards
	s.BlockOther += o.BlockOther
	s.TxShell += o.TxShell
	s.TxVersion += o.TxVersion
	s.MetaComputeUnits += o.MetaComputeUnits
	s.MetaCostUnits += o.MetaCostUnits
	s.MetaFee += o.MetaFee
	s.MetaErr += o.MetaErr
	s.MetaStatus += o.MetaStatus
	s.MetaRewards += o.MetaRewards
	s.MetaLogMessages += o.MetaLogMessages
	s.MetaLoadedAddresses += o.MetaLoadedAddresses
	s.MetaReturnData += o.MetaReturnData
	s.MetaPreBalances += o.MetaPreBalances
	s.MetaPostBalances += o.MetaPostBalances
	s.MetaPreTokenBalances += o.MetaPreTokenBalances
	s.MetaPostTokenBalances += o.MetaPostTokenBalances
	s.MetaInnerInstructions += o.MetaInnerInstructions
	s.MetaOther += o.MetaOther
	s.TxSignatures += o.TxSignatures
	s.MsgAccountKeys += o.MsgAccountKeys
	s.MsgInstructions += o.MsgInstructions
	s.MsgRecentBlockhash += o.MsgRecentBlockhash
	s.MsgAddressTableLookups += o.MsgAddressTableLookups
	s.MsgHeader += o.MsgHeader
	s.MsgOther += o.MsgOther
	s.TxOther += o.TxOther
}

func (s SemanticBytes) Total() uint64 {
	return s.BlockShellAndHeader + s.BlockRewards + s.BlockOther +
		s.TxShell + s.TxVersion +
		s.MetaComputeUnits + s.MetaCostUnits + s.MetaFee + s.MetaErr + s.MetaStatus +
		s.MetaRewards + s.MetaLogMessages + s.MetaLoadedAddresses + s.MetaReturnData +
		s.MetaPreBalances + s.MetaPostBalances + s.MetaPreTokenBalances + s.MetaPostTokenBalances +
		s.MetaInnerInstructions + s.MetaOther +
		s.TxSignatures + s.MsgAccountKeys + s.MsgInstructions + s.MsgRecentBlockhash +
		s.MsgAddressTableLookups + s.MsgHeader + s.MsgOther + s.TxOther
}

type EscapeStats struct {
	StringsWithEscape uint64
	EscQuote          uint64 // \"
	EscBackslash      uint64 // \\
	EscSlash          uint64 // \/
	EscBackspace      uint64 // \b
	EscFormFeed       uint64 // \f
	EscNewline        uint64 // \n
	EscCR             uint64 // \r
	EscTab            uint64 // \t
	EscUnicodeLower   uint64 // \uXXXX with lowercase a-f or digits only
	EscUnicodeUpper   uint64 // \uXXXX with uppercase A-F
	EscHTML           uint64 // \u003c \u003e \u0026
	RawNonASCII       uint64 // strings containing bytes >= 0x80
	RawNonASCIIBytes  uint64
	RawHTMLChar       uint64 // strings containing unescaped <, >, &
	Samples           []string
	Paths             map[string]uint64
}

func (e *EscapeStats) merge(o *EscapeStats) {
	e.StringsWithEscape += o.StringsWithEscape
	e.EscQuote += o.EscQuote
	e.EscBackslash += o.EscBackslash
	e.EscSlash += o.EscSlash
	e.EscBackspace += o.EscBackspace
	e.EscFormFeed += o.EscFormFeed
	e.EscNewline += o.EscNewline
	e.EscCR += o.EscCR
	e.EscTab += o.EscTab
	e.EscUnicodeLower += o.EscUnicodeLower
	e.EscUnicodeUpper += o.EscUnicodeUpper
	e.EscHTML += o.EscHTML
	e.RawNonASCII += o.RawNonASCII
	e.RawNonASCIIBytes += o.RawNonASCIIBytes
	e.RawHTMLChar += o.RawHTMLChar
	for _, s := range o.Samples {
		if len(e.Samples) < maxSamples {
			e.Samples = append(e.Samples, s)
		}
	}
	if len(o.Paths) > 0 {
		if e.Paths == nil {
			e.Paths = make(map[string]uint64)
		}
		for k, v := range o.Paths {
			e.Paths[k] += v
		}
	}
}

type NumberStats struct {
	TotalInts         uint64
	NegInts           uint64
	OverflowUint64    uint64
	TotalFloats       uint64
	FloatSciLower     uint64 // contains 'e'
	FloatSciUpper     uint64 // contains 'E'
	FloatSciPlus      uint64 // contains 'e+' or 'E+'
	FloatSciLeadZero  uint64 // e-05 vs e-5
	FloatTrailingDot0 uint64 // ends with ".0"
	FloatTrailingZero uint64 // fractional ends with '0' (not ".0")
	FloatNegZero      uint64 // "-0" or "-0.0"
	FloatMatchGoJSON  uint64 // matches encoding/json.Marshal(float64)
	FloatMatchStrG    uint64 // matches strconv.FormatFloat(f, 'g', -1, 64)
	FloatMatchStrF    uint64 // matches strconv.FormatFloat(f, 'f', -1, 64)
	FloatMatchRyuDot0 uint64 // matches GoJSON + ".0" when whole
	FloatMismatchSamples []string
	FloatSciSamples      []string
	FloatPaths           map[string]uint64
}

func (n *NumberStats) merge(o *NumberStats) {
	n.TotalInts += o.TotalInts
	n.NegInts += o.NegInts
	n.OverflowUint64 += o.OverflowUint64
	n.TotalFloats += o.TotalFloats
	n.FloatSciLower += o.FloatSciLower
	n.FloatSciUpper += o.FloatSciUpper
	n.FloatSciPlus += o.FloatSciPlus
	n.FloatSciLeadZero += o.FloatSciLeadZero
	n.FloatTrailingDot0 += o.FloatTrailingDot0
	n.FloatTrailingZero += o.FloatTrailingZero
	n.FloatNegZero += o.FloatNegZero
	n.FloatMatchGoJSON += o.FloatMatchGoJSON
	n.FloatMatchStrG += o.FloatMatchStrG
	n.FloatMatchStrF += o.FloatMatchStrF
	n.FloatMatchRyuDot0 += o.FloatMatchRyuDot0
	for _, s := range o.FloatMismatchSamples {
		if len(n.FloatMismatchSamples) < maxSamples {
			n.FloatMismatchSamples = append(n.FloatMismatchSamples, s)
		}
	}
	for _, s := range o.FloatSciSamples {
		if len(n.FloatSciSamples) < maxSamples {
			n.FloatSciSamples = append(n.FloatSciSamples, s)
		}
	}
	if len(o.FloatPaths) > 0 {
		if n.FloatPaths == nil {
			n.FloatPaths = make(map[string]uint64)
		}
		for k, v := range o.FloatPaths {
			n.FloatPaths[k] += v
		}
	}
}

type TokenAmountAudit struct {
	Total               uint64
	AmountNonUint64     uint64
	AmountNonUint64Samp []string
	AmountZero          uint64
	DecimalsDist        map[int]uint64
	UiAmountNull        uint64
	UiAmountIntToken    uint64 // no '.' and no 'e'/'E'
	UiAmountFloatToken  uint64 // has '.' or 'e'/'E'
	UiAmountStrMatch    uint64
	UiAmountStrMismatch uint64
	UiAmountStrMisSamp  []string
	// For non-null uiAmount:
	UiAmtMatchGoJSON   uint64 // encoding/json.Marshal(parseFloat(uiAmountString))
	UiAmtMatchStrG     uint64 // strconv.FormatFloat(f, 'g', -1, 64)
	UiAmtMatchStrF     uint64 // strconv.FormatFloat(f, 'f', -1, 64)
	UiAmtMatchExactStr uint64 // raw uiAmount == uiAmountString
	UiAmtMatchPyFloat  uint64 // GoJSON except whole numbers get ".0" (or Python/ryu)
	UiAmtMatchF64Div   uint64 // parseFloat(amount)/10^decimals formatted via GoJSON
	UiAmtMisGoJSONSamp []string
	UiAmtMisExactSamp  []string
	UiAmtNullSamp      []string
}

func (a *TokenAmountAudit) merge(o *TokenAmountAudit) {
	a.Total += o.Total
	a.AmountNonUint64 += o.AmountNonUint64
	for _, s := range o.AmountNonUint64Samp {
		if len(a.AmountNonUint64Samp) < maxSamples {
			a.AmountNonUint64Samp = append(a.AmountNonUint64Samp, s)
		}
	}
	a.AmountZero += o.AmountZero
	if len(o.DecimalsDist) > 0 {
		if a.DecimalsDist == nil {
			a.DecimalsDist = make(map[int]uint64)
		}
		for k, v := range o.DecimalsDist {
			a.DecimalsDist[k] += v
		}
	}
	a.UiAmountNull += o.UiAmountNull
	a.UiAmountIntToken += o.UiAmountIntToken
	a.UiAmountFloatToken += o.UiAmountFloatToken
	a.UiAmountStrMatch += o.UiAmountStrMatch
	a.UiAmountStrMismatch += o.UiAmountStrMismatch
	for _, s := range o.UiAmountStrMisSamp {
		if len(a.UiAmountStrMisSamp) < maxSamples {
			a.UiAmountStrMisSamp = append(a.UiAmountStrMisSamp, s)
		}
	}
	a.UiAmtMatchGoJSON += o.UiAmtMatchGoJSON
	a.UiAmtMatchStrG += o.UiAmtMatchStrG
	a.UiAmtMatchStrF += o.UiAmtMatchStrF
	a.UiAmtMatchExactStr += o.UiAmtMatchExactStr
	a.UiAmtMatchPyFloat += o.UiAmtMatchPyFloat
	a.UiAmtMatchF64Div += o.UiAmtMatchF64Div
	for _, s := range o.UiAmtMisGoJSONSamp {
		if len(a.UiAmtMisGoJSONSamp) < maxSamples {
			a.UiAmtMisGoJSONSamp = append(a.UiAmtMisGoJSONSamp, s)
		}
	}
	for _, s := range o.UiAmtMisExactSamp {
		if len(a.UiAmtMisExactSamp) < maxSamples {
			a.UiAmtMisExactSamp = append(a.UiAmtMisExactSamp, s)
		}
	}
	for _, s := range o.UiAmtNullSamp {
		if len(a.UiAmtNullSamp) < maxSamples {
			a.UiAmtNullSamp = append(a.UiAmtNullSamp, s)
		}
	}
}

type InstrSubStats struct {
	TotalCount       uint64
	RawCount         uint64
	ParsedCount      uint64
	OtherCount       uint64
	TotalBytes       uint64
	RawBytes         uint64
	ParsedBytes      uint64
	// Sub-field byte breakdown (key+value bytes)
	AccountsBytes    uint64
	DataBytes        uint64
	ProgramIdBytes   uint64
	ProgramBytes     uint64
	ParsedFieldBytes uint64
	StackHeightBytes uint64
	// Pubkey resolution
	RawProgramIdTotal uint64
	RawProgramIdInAK  uint64
	RawAccountsTotal  uint64
	RawAccountsInAK   uint64
	ParsedProgIdTotal uint64
	ParsedProgIdInAK  uint64
	// Raw instruction data stats
	DataEmpty        uint64
	DataValidB58     uint64
	DataCanonB58     uint64
	DataInvalidB58   uint64
	DataValidB64     uint64
	DataInvalidSamp  []string
	DataRawStrBytes  uint64
	DataDecodedBytes uint64
	DataLenHist      map[int]uint64 // bucketed or exact len
	Disc1            map[uint8]uint64
	Disc4            map[uint32]uint64
	Disc8            map[uint64]uint64
	// stackHeight distribution
	StackHeightDist  map[string]uint64
}

func (s *InstrSubStats) merge(o *InstrSubStats) {
	s.TotalCount += o.TotalCount
	s.RawCount += o.RawCount
	s.ParsedCount += o.ParsedCount
	s.OtherCount += o.OtherCount
	s.TotalBytes += o.TotalBytes
	s.RawBytes += o.RawBytes
	s.ParsedBytes += o.ParsedBytes
	s.AccountsBytes += o.AccountsBytes
	s.DataBytes += o.DataBytes
	s.ProgramIdBytes += o.ProgramIdBytes
	s.ProgramBytes += o.ProgramBytes
	s.ParsedFieldBytes += o.ParsedFieldBytes
	s.StackHeightBytes += o.StackHeightBytes
	s.RawProgramIdTotal += o.RawProgramIdTotal
	s.RawProgramIdInAK += o.RawProgramIdInAK
	s.RawAccountsTotal += o.RawAccountsTotal
	s.RawAccountsInAK += o.RawAccountsInAK
	s.ParsedProgIdTotal += o.ParsedProgIdTotal
	s.ParsedProgIdInAK += o.ParsedProgIdInAK
	s.DataEmpty += o.DataEmpty
	s.DataValidB58 += o.DataValidB58
	s.DataCanonB58 += o.DataCanonB58
	s.DataInvalidB58 += o.DataInvalidB58
	s.DataValidB64 += o.DataValidB64
	for _, smp := range o.DataInvalidSamp {
		if len(s.DataInvalidSamp) < maxSamples {
			s.DataInvalidSamp = append(s.DataInvalidSamp, smp)
		}
	}
	s.DataRawStrBytes += o.DataRawStrBytes
	s.DataDecodedBytes += o.DataDecodedBytes
	mergeIntMap(&s.DataLenHist, o.DataLenHist)
	mergeU8Map(&s.Disc1, o.Disc1)
	mergeU32Map(&s.Disc4, o.Disc4)
	mergeU64Map(&s.Disc8, o.Disc8)
	mergeStrMap(&s.StackHeightDist, o.StackHeightDist)
}

type ParsedTypeStats struct {
	TopCount   uint64
	InnerCount uint64
	TotalBytes uint64
	InfoKeys   map[string]uint64
}

func (p *ParsedTypeStats) merge(o *ParsedTypeStats) {
	p.TopCount += o.TopCount
	p.InnerCount += o.InnerCount
	p.TotalBytes += o.TotalBytes
	mergeStrMap(&p.InfoKeys, o.InfoKeys)
}

type BlockSummary struct {
	Index             int
	ByteLen           int
	BlockNumber       int64
	HasBlockNumber    bool
	BlockHeight       int64
	HasBlockHeight    bool
	BlockTime         int64
	HasBlockTime      bool
	ParentSlot        int64
	HasParentSlot     bool
	Blockhash         string
	PreviousBlockhash string
	TxCount           int
	VoteTxCount       int
	FailedTxCount     int
	UniqueAKInBlock   int
	UniqueRBHInBlock  int
	RewardsCount      int
}

type WorkerStats struct {
	BlocksProcessed uint64
	TotalBlockBytes uint64
	BlockSummaries  []BlockSummary

	TokenBytes    TokenByteStats
	SemBytes      SemanticBytes
	Paths         map[string]*PathStats
	Escapes       EscapeStats
	Numbers       NumberStats

	// Transactions
	TxCount            uint64
	VoteTxCount        uint64
	VoteTxBytes        uint64
	NonVoteTxBytes     uint64
	FailedTxCount      uint64
	FailedTxBytes      uint64
	VersionDist        map[string]uint64
	ErrDist            map[string]uint64
	StatusDist         map[string]uint64
	StatusErrMatch     uint64
	StatusErrMismatch  uint64
	StatusErrMisSamp   []string

	// Fee / CU / CostUnits
	FeeDist            map[uint64]uint64
	FeeZero            uint64
	FeeMax             uint64
	FeeMatchesDelta0   uint64
	CUCount            uint64
	CUZero             uint64
	CUMax              uint64
	CUSum              uint64
	CostUnitsCount     uint64
	CostUnitsZero      uint64
	CostUnitsMax       uint64
	CostUnitsSum       uint64
	CostUnitsLtCU      uint64
	CostUnitsEqCU      uint64

	// Signatures
	SigTotal           uint64
	SigPerTxDist       map[int]uint64
	SigValidB58        uint64
	SigCanonB58        uint64
	SigLen64           uint64
	SigNon64Samp       []string
	SigHashes          map[[16]byte]uint32

	// AccountKeys
	AKTotal            uint64
	AKBytesPubkey      uint64
	AKBytesMeta        uint64 // signer, writable, source + keys/syntax
	AKValidB58         uint64
	AKCanonB58         uint64
	AKLen32            uint64
	AKNon32Samp        []string
	AKSourceDist       map[string]uint64
	AKComboDist        map[string]uint64 // source|signer|writable
	AKCanonOrderOK     uint64            // txs obeying 6-tier Solana canonical order
	AKCanonOrderViol   uint64
	AKCanonOrderSamp   []string
	AKHasDupInTx       uint64
	AKCounts           map[string]uint64
	AKPerTxHist        map[int]uint64

	// RecentBlockhash
	RBHTotal           uint64
	RBHValidB58        uint64
	RBHCanonB58        uint64
	RBHLen32           uint64
	RBHCounts          map[string]uint64

	// Balances
	BalEntryTotal      uint64
	BalLenMismatchAK   uint64
	BalPrePostLenMis   uint64
	BalUnchanged       uint64
	BalChanged         uint64
	BalZeroPre         uint64
	BalZeroPost        uint64
	BalDeltaDist       map[int64]uint64
	BalCommonValues    map[uint64]uint64
	BalMaxVal          uint64

	// TokenBalances
	PreTBTotal         uint64
	PostTBTotal        uint64
	TBMatchedPair      uint64 // same accountIndex in pre & post
	TBMatchedSameMeta  uint64 // same (accountIndex, mint, owner, programId, decimals)
	TBMatchedSameAmt   uint64 // and same amount!
	TBPreOnly          uint64 // closed token account
	TBPostOnly         uint64 // newly opened token account
	TBMintCounts       map[string]uint64
	TBOwnerCounts      map[string]uint64
	TBProgramCounts    map[string]uint64
	TBMintInAK         uint64
	TBOwnerInAK        uint64
	TBProgInAK         uint64
	TBFieldBytes       map[string]uint64
	TBTokenAmountAudit TokenAmountAudit

	// Instructions & InnerInstructions
	TopInstr           InstrSubStats
	InnerInstr         InstrSubStats
	InnerGroupCount    uint64
	InnerGroupEmptyTx  uint64
	InnerIndexMonotone uint64
	InnerIndexNonMono  uint64
	ProgramIdCounts    map[string]uint64
	ProgNameToIds      map[string]map[string]uint64
	ProgIdToNames      map[string]map[string]uint64
	ParsedTypes        map[string]*ParsedTypeStats
	ParsedInfoPubTotal uint64
	ParsedInfoPubInAK  uint64
	ParsedTokenAudit   TokenAmountAudit
	MemoCount          uint64
	MemoBytes          uint64
	MemoNonASCII       uint64
	MemoSamples        []string

	// Optional / rare fields
	LogMsgTxCount      uint64
	LogMsgLineCount    uint64
	BlockRewardCount   uint64
	TxRewardNonNull    uint64
	LoadedAddrCount    uint64
	ATLCount           uint64
	ReturnDataCount    uint64
	B58BlockhashValid  uint64
	B58BlockhashTotal  uint64
}

func newWorkerStats() *WorkerStats {
	return &WorkerStats{
		Paths:           make(map[string]*PathStats, 256),
		VersionDist:     make(map[string]uint64),
		ErrDist:         make(map[string]uint64),
		StatusDist:      make(map[string]uint64),
		FeeDist:         make(map[uint64]uint64),
		SigPerTxDist:    make(map[int]uint64),
		SigHashes:       make(map[[16]byte]uint32, 4096),
		AKSourceDist:    make(map[string]uint64),
		AKComboDist:     make(map[string]uint64),
		AKCounts:        make(map[string]uint64, 8192),
		AKPerTxHist:     make(map[int]uint64),
		RBHCounts:       make(map[string]uint64, 512),
		BalDeltaDist:    make(map[int64]uint64),
		BalCommonValues: make(map[uint64]uint64),
		TBMintCounts:    make(map[string]uint64, 1024),
		TBOwnerCounts:   make(map[string]uint64, 4096),
		TBProgramCounts: make(map[string]uint64),
		TBFieldBytes:    make(map[string]uint64),
		ProgramIdCounts: make(map[string]uint64, 1024),
		ProgNameToIds:   make(map[string]map[string]uint64),
		ProgIdToNames:   make(map[string]map[string]uint64),
		ParsedTypes:     make(map[string]*ParsedTypeStats, 64),
	}
}

func (w *WorkerStats) getPath(p string) *PathStats {
	ps := w.Paths[p]
	if ps == nil {
		ps = &PathStats{}
		w.Paths[p] = ps
	}
	return ps
}

func (w *WorkerStats) merge(o *WorkerStats) {
	w.BlocksProcessed += o.BlocksProcessed
	w.TotalBlockBytes += o.TotalBlockBytes
	w.BlockSummaries = append(w.BlockSummaries, o.BlockSummaries...)

	w.TokenBytes.add(o.TokenBytes)
	w.SemBytes.add(o.SemBytes)
	for k, v := range o.Paths {
		w.getPath(k).merge(v)
	}
	w.Escapes.merge(&o.Escapes)
	w.Numbers.merge(&o.Numbers)

	w.TxCount += o.TxCount
	w.VoteTxCount += o.VoteTxCount
	w.VoteTxBytes += o.VoteTxBytes
	w.NonVoteTxBytes += o.NonVoteTxBytes
	w.FailedTxCount += o.FailedTxCount
	w.FailedTxBytes += o.FailedTxBytes
	mergeStrMap(&w.VersionDist, o.VersionDist)
	mergeStrMap(&w.ErrDist, o.ErrDist)
	mergeStrMap(&w.StatusDist, o.StatusDist)
	w.StatusErrMatch += o.StatusErrMatch
	w.StatusErrMismatch += o.StatusErrMismatch
	appendSamples(&w.StatusErrMisSamp, o.StatusErrMisSamp)

	mergeTopU64Map(&w.FeeDist, o.FeeDist, 50000)
	w.FeeZero += o.FeeZero
	if o.FeeMax > w.FeeMax {
		w.FeeMax = o.FeeMax
	}
	w.FeeMatchesDelta0 += o.FeeMatchesDelta0
	w.CUCount += o.CUCount
	w.CUZero += o.CUZero
	if o.CUMax > w.CUMax {
		w.CUMax = o.CUMax
	}
	w.CUSum += o.CUSum
	w.CostUnitsCount += o.CostUnitsCount
	w.CostUnitsZero += o.CostUnitsZero
	if o.CostUnitsMax > w.CostUnitsMax {
		w.CostUnitsMax = o.CostUnitsMax
	}
	w.CostUnitsSum += o.CostUnitsSum
	w.CostUnitsLtCU += o.CostUnitsLtCU
	w.CostUnitsEqCU += o.CostUnitsEqCU

	w.SigTotal += o.SigTotal
	mergeIntMap(&w.SigPerTxDist, o.SigPerTxDist)
	w.SigValidB58 += o.SigValidB58
	w.SigCanonB58 += o.SigCanonB58
	w.SigLen64 += o.SigLen64
	appendSamples(&w.SigNon64Samp, o.SigNon64Samp)
	for k, v := range o.SigHashes {
		w.SigHashes[k] += v
	}

	w.AKTotal += o.AKTotal
	w.AKBytesPubkey += o.AKBytesPubkey
	w.AKBytesMeta += o.AKBytesMeta
	w.AKValidB58 += o.AKValidB58
	w.AKCanonB58 += o.AKCanonB58
	w.AKLen32 += o.AKLen32
	appendSamples(&w.AKNon32Samp, o.AKNon32Samp)
	mergeStrMap(&w.AKSourceDist, o.AKSourceDist)
	mergeStrMap(&w.AKComboDist, o.AKComboDist)
	w.AKCanonOrderOK += o.AKCanonOrderOK
	w.AKCanonOrderViol += o.AKCanonOrderViol
	appendSamples(&w.AKCanonOrderSamp, o.AKCanonOrderSamp)
	w.AKHasDupInTx += o.AKHasDupInTx
	mergeStrMap(&w.AKCounts, o.AKCounts)
	mergeIntMap(&w.AKPerTxHist, o.AKPerTxHist)

	w.RBHTotal += o.RBHTotal
	w.RBHValidB58 += o.RBHValidB58
	w.RBHCanonB58 += o.RBHCanonB58
	w.RBHLen32 += o.RBHLen32
	mergeStrMap(&w.RBHCounts, o.RBHCounts)

	w.BalEntryTotal += o.BalEntryTotal
	w.BalLenMismatchAK += o.BalLenMismatchAK
	w.BalPrePostLenMis += o.BalPrePostLenMis
	w.BalUnchanged += o.BalUnchanged
	w.BalChanged += o.BalChanged
	w.BalZeroPre += o.BalZeroPre
	w.BalZeroPost += o.BalZeroPost
	mergeTopI64Map(&w.BalDeltaDist, o.BalDeltaDist, 50000)
	mergeTopU64Map(&w.BalCommonValues, o.BalCommonValues, 50000)
	if o.BalMaxVal > w.BalMaxVal {
		w.BalMaxVal = o.BalMaxVal
	}

	w.PreTBTotal += o.PreTBTotal
	w.PostTBTotal += o.PostTBTotal
	w.TBMatchedPair += o.TBMatchedPair
	w.TBMatchedSameMeta += o.TBMatchedSameMeta
	w.TBMatchedSameAmt += o.TBMatchedSameAmt
	w.TBPreOnly += o.TBPreOnly
	w.TBPostOnly += o.TBPostOnly
	mergeStrMap(&w.TBMintCounts, o.TBMintCounts)
	mergeStrMap(&w.TBOwnerCounts, o.TBOwnerCounts)
	mergeStrMap(&w.TBProgramCounts, o.TBProgramCounts)
	w.TBMintInAK += o.TBMintInAK
	w.TBOwnerInAK += o.TBOwnerInAK
	w.TBProgInAK += o.TBProgInAK
	mergeStrMap(&w.TBFieldBytes, o.TBFieldBytes)
	w.TBTokenAmountAudit.merge(&o.TBTokenAmountAudit)

	w.TopInstr.merge(&o.TopInstr)
	w.InnerInstr.merge(&o.InnerInstr)
	w.InnerGroupCount += o.InnerGroupCount
	w.InnerGroupEmptyTx += o.InnerGroupEmptyTx
	w.InnerIndexMonotone += o.InnerIndexMonotone
	w.InnerIndexNonMono += o.InnerIndexNonMono
	mergeStrMap(&w.ProgramIdCounts, o.ProgramIdCounts)
	for k, sub := range o.ProgNameToIds {
		if w.ProgNameToIds[k] == nil {
			w.ProgNameToIds[k] = make(map[string]uint64)
		}
		for k2, v2 := range sub {
			w.ProgNameToIds[k][k2] += v2
		}
	}
	for k, sub := range o.ProgIdToNames {
		if w.ProgIdToNames[k] == nil {
			w.ProgIdToNames[k] = make(map[string]uint64)
		}
		for k2, v2 := range sub {
			w.ProgIdToNames[k][k2] += v2
		}
	}
	for k, v := range o.ParsedTypes {
		dst := w.ParsedTypes[k]
		if dst == nil {
			dst = &ParsedTypeStats{}
			w.ParsedTypes[k] = dst
		}
		dst.merge(v)
	}
	w.ParsedInfoPubTotal += o.ParsedInfoPubTotal
	w.ParsedInfoPubInAK += o.ParsedInfoPubInAK
	w.ParsedTokenAudit.merge(&o.ParsedTokenAudit)
	w.MemoCount += o.MemoCount
	w.MemoBytes += o.MemoBytes
	w.MemoNonASCII += o.MemoNonASCII
	appendSamples(&w.MemoSamples, o.MemoSamples)

	w.LogMsgTxCount += o.LogMsgTxCount
	w.LogMsgLineCount += o.LogMsgLineCount
	w.BlockRewardCount += o.BlockRewardCount
	w.TxRewardNonNull += o.TxRewardNonNull
	w.LoadedAddrCount += o.LoadedAddrCount
	w.ATLCount += o.ATLCount
	w.ReturnDataCount += o.ReturnDataCount
	w.B58BlockhashValid += o.B58BlockhashValid
	w.B58BlockhashTotal += o.B58BlockhashTotal
}

func appendSamples(dst *[]string, src []string) {
	for _, s := range src {
		if len(*dst) < maxSamples {
			*dst = append(*dst, s)
		}
	}
}

func mergeStrMap(dst *map[string]uint64, src map[string]uint64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[string]uint64, len(src))
	}
	for k, v := range src {
		(*dst)[k] += v
	}
}

func mergeIntMap(dst *map[int]uint64, src map[int]uint64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[int]uint64, len(src))
	}
	for k, v := range src {
		(*dst)[k] += v
	}
}

func mergeU8Map(dst *map[uint8]uint64, src map[uint8]uint64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[uint8]uint64, len(src))
	}
	for k, v := range src {
		(*dst)[k] += v
	}
}

func mergeU32Map(dst *map[uint32]uint64, src map[uint32]uint64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[uint32]uint64, len(src))
	}
	for k, v := range src {
		(*dst)[k] += v
	}
}

func mergeU64Map(dst *map[uint64]uint64, src map[uint64]uint64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[uint64]uint64, len(src))
	}
	for k, v := range src {
		(*dst)[k] += v
	}
}

func mergeTopU64Map(dst *map[uint64]uint64, src map[uint64]uint64, capLimit int) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[uint64]uint64)
	}
	for k, v := range src {
		if _, ok := (*dst)[k]; ok || len(*dst) < capLimit {
			(*dst)[k] += v
		}
	}
}

func mergeTopI64Map(dst *map[int64]uint64, src map[int64]uint64, capLimit int) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[int64]uint64)
	}
	for k, v := range src {
		if _, ok := (*dst)[k]; ok || len(*dst) < capLimit {
			(*dst)[k] += v
		}
	}
}

type kvStr struct {
	K string
	V uint64
}

func topStrMap(m map[string]uint64, limit int) []kvStr {
	arr := make([]kvStr, 0, len(m))
	for k, v := range m {
		arr = append(arr, kvStr{k, v})
	}
	sort.Slice(arr, func(i, j int) bool {
		if arr[i].V != arr[j].V {
			return arr[i].V > arr[j].V
		}
		return arr[i].K < arr[j].K
	})
	if limit > 0 && len(arr) > limit {
		return arr[:limit]
	}
	return arr
}

func topKShare(m map[string]uint64, ks []int) (total uint64, unique int, shares []string) {
	arr := topStrMap(m, 0)
	unique = len(arr)
	for _, x := range arr {
		total += x.V
	}
	var cum uint64
	ki := 0
	for i, x := range arr {
		cum += x.V
		for ki < len(ks) && i+1 == ks[ki] {
			pct := 0.0
			if total > 0 {
				pct = 100.0 * float64(cum) / float64(total)
			}
			shares = append(shares, fmt.Sprintf("Top %d: %.2f%%", ks[ki], pct))
			ki++
		}
	}
	for ki < len(ks) {
		shares = append(shares, fmt.Sprintf("Top %d: 100.00%%", ks[ki]))
		ki++
	}
	return
}
