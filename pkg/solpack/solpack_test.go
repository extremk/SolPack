package solpack

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"solpack/internal/zstdwrap"
)

func TestZigZagAndVarint(t *testing.T) {
	vals := []int64{0, 1, -1, 2, -2, 127, -128, 1000000, -1000000, math.MaxInt64, math.MinInt64}
	w := NewByteWriter(128)
	for _, v := range vals {
		w.WriteSvarint(v)
	}
	r := NewByteReader(w.Buf)
	for _, want := range vals {
		got, err := r.ReadSvarint()
		if err != nil {
			t.Fatalf("ReadSvarint: %v", err)
		}
		if got != want {
			t.Fatalf("svarint mismatch: got %d want %d", got, want)
		}
	}
}

func TestBase58Roundtrip(t *testing.T) {
	// Well-known Solana pubkeys
	known := []string{
		StrTokenProgram,
		StrToken2022Program,
		StrSystemProgram,
		StrATAProgram,
		StrMemoV2Program,
		"So11111111111111111111111111111111111111112",
		"11111111111111111111111111111112",
	}
	for _, s := range known {
		pk, ok := DecodeBase5832([]byte(s))
		if !ok {
			t.Fatalf("DecodeBase5832(%q) failed", s)
		}
		re := EncodeBase58String(pk[:])
		if re != s {
			t.Fatalf("Base5832 roundtrip mismatch: got %q want %q", re, s)
		}
		gen, ok := DecodeBase58([]byte(s), nil)
		if !ok || !bytes.Equal(gen, pk[:]) {
			t.Fatalf("DecodeBase58(%q) mismatch vs DecodeBase5832", s)
		}
	}

	// Random byte lengths including 0, 1, 5, 9, 32, 64, 488, 1239 + leading zeros + all 0xFF
	lengths := []int{0, 1, 2, 5, 8, 9, 16, 31, 32, 33, 64, 128, 488, 1239}
	for _, ln := range lengths {
		src := make([]byte, ln)
		if ln > 0 {
			_, _ = rand.Read(src)
		}
		testB58Bytes(t, src)

		// All zeros
		zeros := make([]byte, ln)
		testB58Bytes(t, zeros)

		// All 0xFF
		ones := bytes.Repeat([]byte{0xFF}, ln)
		testB58Bytes(t, ones)

		// Leading zeros + random
		if ln > 3 {
			lead := make([]byte, ln)
			_, _ = rand.Read(lead[3:])
			testB58Bytes(t, lead)
		}
	}
}

func testB58Bytes(t *testing.T, src []byte) {
	t.Helper()
	enc := AppendEncodeBase58(nil, src)
	dec, ok := DecodeBase58(enc, nil)
	if !ok {
		t.Fatalf("DecodeBase58 failed for len=%d enc=%q", len(src), string(enc))
	}
	if !bytes.Equal(dec, src) {
		t.Fatalf("Base58 mismatch len=%d: got %x want %x", len(src), dec, src)
	}
	if len(src) == 32 {
		pk, ok := DecodeBase5832(enc)
		if !ok || !bytes.Equal(pk[:], src) {
			t.Fatalf("DecodeBase5832 mismatch for %q", string(enc))
		}
	}
	if len(src) == 64 {
		sig, ok := DecodeBase5864(enc)
		if !ok || !bytes.Equal(sig[:], src) {
			t.Fatalf("DecodeBase5864 mismatch for %q", string(enc))
		}
	}
}

func TestRyuAndUiAmount(t *testing.T) {
	// Exact samples from tools/profiler/profile_report.md!
	cases := []struct {
		amt       uint64
		dec       uint8
		isTB      bool
		wantUiAmt string
		wantUiStr string
	}{
		{0, 6, true, "null", "0"},
		{0, 6, false, "0.0", "0"},
		{100000000, 6, true, "100.0", "100"},
		{388074, 0, true, "388074.0", "388074"},
		{188, 9, false, "1.88e-7", "0.000000188"},
		{1724, 9, false, "1.724e-6", "0.000001724"},
		{96, 9, false, "9.6e-8", "0.000000096"},
		{50, 9, false, "5e-8", "0.00000005"},
		{10823307016897985, 6, true, "10823307016.897984", "10823307016.897985"},
		{9232910102076527, 6, true, "9232910102.076529", "9232910102.076527"},
		{218916411215298342, 9, true, "218916411.21529832", "218916411.215298342"},
		{42982206080410789, 9, true, "42982206.08041079", "42982206.080410789"},
		{10784497778713001, 6, true, "10784497778.713", "10784497778.713001"},
	}
	for _, tc := range cases {
		gotAmt := string(AppendUiAmount(nil, tc.amt, tc.dec, tc.isTB))
		if gotAmt != tc.wantUiAmt {
			t.Errorf("AppendUiAmount(%d, %d, %v) = %q, want %q", tc.amt, tc.dec, tc.isTB, gotAmt, tc.wantUiAmt)
		}
		gotStr := string(AppendUiAmountString(nil, tc.amt, tc.dec))
		if gotStr != tc.wantUiStr {
			t.Errorf("AppendUiAmountString(%d, %d) = %q, want %q", tc.amt, tc.dec, gotStr, tc.wantUiStr)
		}
	}
}

func TestSerdeJSONString(t *testing.T) {
	in := "<>&\"\\\b\f\n\r\t\x13影子"
	got := string(AppendSerdeJSONString(nil, in))
	want := `"<>&\"\\\b\f\n\r\t\u0013影子"`
	if got != want {
		t.Fatalf("AppendSerdeJSONString mismatch:\n got: %s\nwant: %s", got, want)
	}
}

func TestSyntheticEdgeCasesRoundtrip(t *testing.T) {
	// Construct a 2-block JSON array exercising ALL critical lossless edge cases:
	// - Top-level framing "[" + block0 + "\n," + block1 + "\n]"
	// - Legacy tx (no addressTableLookups) AND v0 tx (with addressTableLookups + LUT mismatch!)
	// - Demoted writable accountKeys (tier inversion: readonly -> writable)
	// - preTokenBalances & postTokenBalances: unchanged, changed, preOnly, postOnly, amount=="0" -> uiAmount:null
	// - returnData canonical base64
	// - Top & inner raw instructions (empty data "", canonical base58 data)
	// - Parsed instructions: transferChecked (amount=="0" -> uiAmount:0.0), createIdempotent, closeAccount,
	//   getAccountDataSize, spl-memo with \u0013 + raw UTF-8 + raw < > &, AND rare generic parsed instructions
	//   (spl-token:batch nested instructions, setAuthority with null newAuthority & outside-AK pubkey,
	//   transferCheckedWithFee)!
	// - Non-standard fallback tx (meta.err != null, meta.rewards != null)
	sig1 := EncodeBase58String(bytes.Repeat([]byte{0x11}, 64))
	sig2 := EncodeBase58String(bytes.Repeat([]byte{0x22}, 64))
	sig3 := EncodeBase58String(bytes.Repeat([]byte{0x33}, 64))
	bh0 := EncodeBase58String(bytes.Repeat([]byte{0xA0}, 32))
	bh1 := EncodeBase58String(bytes.Repeat([]byte{0xA1}, 32))
	bh2 := EncodeBase58String(bytes.Repeat([]byte{0xA2}, 32))
	pkUser := EncodeBase58String(bytes.Repeat([]byte{0x01}, 32))
	pkMint := EncodeBase58String(bytes.Repeat([]byte{0x02}, 32))
	pkATA := EncodeBase58String(bytes.Repeat([]byte{0x03}, 32))
	pkDest := EncodeBase58String(bytes.Repeat([]byte{0x04}, 32))
	pkLUT := EncodeBase58String(bytes.Repeat([]byte{0x05}, 32))
	pkOutside := EncodeBase58String(bytes.Repeat([]byte{0x06}, 32))
	rawData := EncodeBase58String([]byte{0x02, 0x40, 0x0d, 0x03, 0x00})

	block0 := `{"blockHeight":100,"blockNumber":200,"blockTime":1700000000,"blockhash":"` + bh1 + `","parentSlot":199,"previousBlockhash":"` + bh0 + `","transactions":[` +
		// Tx 0: v0 with LUT, demoted writable key, returnData, tokenBalances (preOnly, unchanged, changed, postOnly, zero->null), inner instructions, batch + setAuthority(null) + transferCheckedWithFee
		`{"meta":{"computeUnitsConsumed":10000,"costUnits":12111,"err":null,"fee":5000,"innerInstructions":[{"index":0,"instructions":[` +
		`{"parsed":{"info":{"authority":"` + pkUser + `","destination":"` + pkDest + `","mint":"` + pkMint + `","source":"` + pkATA + `","tokenAmount":{"amount":"0","decimals":6,"uiAmount":0.0,"uiAmountString":"0"}},"type":"transferChecked"},"program":"spl-token","programId":"` + StrTokenProgram + `","stackHeight":2},` +
		`{"parsed":{"info":{"extensionTypes":["immutableOwner"],"mint":"` + pkMint + `"},"type":"getAccountDataSize"},"program":"spl-token","programId":"` + StrToken2022Program + `","stackHeight":2},` +
		`{"parsed":{"info":{"instructions":[{"info":{"amount":"100","authority":"` + pkUser + `","destination":"` + pkDest + `","source":"` + pkATA + `"},"type":"transfer"}]},"type":"batch"},"program":"spl-token","programId":"` + StrToken2022Program + `","stackHeight":3},` +
		`{"parsed":{"info":{"authority":"` + pkUser + `","authorityType":"mintTokens","mint":"` + pkMint + `","newAuthority":null},"type":"setAuthority"},"program":"spl-token","programId":"` + StrTokenProgram + `","stackHeight":2},` +
		`{"parsed":{"info":{"authority":"` + pkUser + `","authorityType":"mintTokens","mint":"` + pkMint + `","newAuthority":"` + pkOutside + `"},"type":"setAuthority"},"program":"spl-token","programId":"` + StrTokenProgram + `","stackHeight":2},` +
		`{"parsed":{"info":{"authority":"` + pkUser + `","destination":"` + pkDest + `","feeAmount":{"amount":"50","decimals":9,"uiAmount":5e-8,"uiAmountString":"0.00000005"},"mint":"` + pkMint + `","source":"` + pkATA + `","tokenAmount":{"amount":"1724","decimals":9,"uiAmount":1.724e-6,"uiAmountString":"0.000001724"}},"type":"transferCheckedWithFee"},"program":"spl-token","programId":"` + StrToken2022Program + `","stackHeight":2},` +
		`{"accounts":["` + pkUser + `","` + pkDest + `"],"data":"` + rawData + `","programId":"` + StrSystemProgram + `","stackHeight":4}` +
		`]}],"postBalances":[995000,2039280,0,1,1,1,1],"postTokenBalances":[` +
		`{"accountIndex":1,"mint":"` + pkMint + `","owner":"` + pkUser + `","programId":"` + StrTokenProgram + `","uiTokenAmount":{"amount":"0","decimals":6,"uiAmount":null,"uiAmountString":"0"}},` +
		`{"accountIndex":2,"mint":"` + pkMint + `","owner":"` + pkOutside + `","programId":"` + StrToken2022Program + `","uiTokenAmount":{"amount":"500000000","decimals":6,"uiAmount":500.0,"uiAmountString":"500"}}` +
		`],"preBalances":[1000000,2039280,100,1,1,1,1],"preTokenBalances":[` +
		`{"accountIndex":0,"mint":"` + pkMint + `","owner":"` + pkUser + `","programId":"` + StrTokenProgram + `","uiTokenAmount":{"amount":"100000000","decimals":6,"uiAmount":100.0,"uiAmountString":"100"}},` +
		`{"accountIndex":1,"mint":"` + pkMint + `","owner":"` + pkUser + `","programId":"` + StrTokenProgram + `","uiTokenAmount":{"amount":"10823307016897985","decimals":6,"uiAmount":10823307016.897984,"uiAmountString":"10823307016.897985"}}` +
		`],"returnData":{"data":["AQIDBA==","base64"],"programId":"` + StrSystemProgram + `"},"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[` +
		`{"pubkey":"` + pkUser + `","signer":true,"source":"transaction","writable":true},` +
		`{"pubkey":"` + pkATA + `","signer":false,"source":"transaction","writable":false},` +
		`{"pubkey":"` + pkDest + `","signer":false,"source":"transaction","writable":true},` + // demoted writable inversion!
		`{"pubkey":"` + pkMint + `","signer":false,"source":"lookupTable","writable":false},` +
		`{"pubkey":"` + StrSystemProgram + `","signer":false,"source":"transaction","writable":false},` +
		`{"pubkey":"` + StrTokenProgram + `","signer":false,"source":"transaction","writable":false},` +
		`{"pubkey":"` + StrToken2022Program + `","signer":false,"source":"transaction","writable":false}` +
		`],"addressTableLookups":[{"accountKey":"` + pkLUT + `","readonlyIndexes":[1,2],"writableIndexes":[0]}],"instructions":[` +
		`{"accounts":[],"data":"","programId":"` + StrSystemProgram + `","stackHeight":1},` +
		`{"parsed":"\u0013<>&\"影子\n","program":"spl-memo","programId":"` + StrMemoV2Program + `","stackHeight":1}` +
		`],"recentBlockhash":"` + bh0 + `"},"signatures":["` + sig1 + `","` + sig2 + `"]},"version":0}` +
		`]}`

	block1 := `{"blockHeight":101,"blockNumber":201,"blockTime":1700000001,"blockhash":"` + bh2 + `","parentSlot":200,"previousBlockhash":"` + bh1 + `","transactions":[` +
		// Tx 0: legacy tx with non-null err & non-Ok status to exercise fallback_generic
		`{"meta":{"computeUnitsConsumed":500,"costUnits":1840,"err":{"InstructionError":[0,"Custom"]},"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":[],"status":{"Err":{"InstructionError":[0,"Custom"]}}},"transaction":{"message":{"accountKeys":[` +
		`{"pubkey":"` + pkUser + `","signer":true,"source":"transaction","writable":true},` +
		`{"pubkey":"` + StrSystemProgram + `","signer":false,"source":"transaction","writable":false}` +
		`],"instructions":[` +
		`{"parsed":{"info":{"destination":"` + pkUser + `","lamports":1234,"source":"` + pkUser + `"},"type":"transfer"},"program":"system","programId":"` + StrSystemProgram + `","stackHeight":1}` +
		`],"recentBlockhash":"` + bh1 + `"},"signatures":["` + sig3 + `"]},"version":"legacy"}` +
		`]}`

	rawJSON := []byte("[" + block0 + "\n," + block1 + "\n]")

	// Test determinism across workers=1 and workers=4, plus full zstd Compress/Decompress roundtrip!
	bin1, err := Encode(rawJSON, Options{Workers: 1})
	if err != nil {
		t.Fatalf("Encode(W=1): %v", err)
	}
	bin4, err := Encode(rawJSON, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Encode(W=4): %v", err)
	}
	if !bytes.Equal(bin1, bin4) {
		t.Fatalf("Encode output not deterministic between W=1 (%d B) and W=4 (%d B)", len(bin1), len(bin4))
	}

	gotJSON, err := Decode(bin1, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(gotJSON, rawJSON) {
		minLen := len(rawJSON)
		if len(gotJSON) < minLen {
			minLen = len(gotJSON)
		}
		diff := -1
		for i := 0; i < minLen; i++ {
			if rawJSON[i] != gotJSON[i] {
				diff = i
				break
			}
		}
		t.Fatalf("Roundtrip JSON mismatch at byte %d (len got=%d want=%d)\nWANT: %s\nGOT:  %s",
			diff, len(gotJSON), len(rawJSON), string(rawJSON), string(gotJSON))
	}

	// Test full zstd Compress -> Decompress roundtrip
	zst, err := Compress(rawJSON, Options{Workers: 2}, zstdwrap.DefaultLazy15Config())
	if err != nil {
		t.Fatalf("Compress: %v", err)
	}
	rt2, err := Decompress(zst, Options{Workers: 2})
	if err != nil {
		t.Fatalf("Decompress: %v", err)
	}
	if !bytes.Equal(rt2, rawJSON) {
		t.Fatalf("Compress->Decompress roundtrip mismatch")
	}

	// Verify InspectSections (SLPK v11)
	ci, err := InspectSections(bin1)
	if err != nil {
		t.Fatalf("InspectSections: %v", err)
	}
	if ci.Version != FormatVersion || FormatVersion != 11 {
		t.Fatalf("unexpected container version: got %d (FormatVersion=%d), want 11", ci.Version, FormatVersion)
	}
	if ci.NumBlocks != 2 || ci.NumTxs != 2 || len(ci.Sections) != len(CanonicalSectionOrder) {
		t.Fatalf("unexpected container info: %+v", ci)
	}

	// Verify CompressSLPK determinism (W=1 vs W=4) and DecodeToWriter byte-exact parity
	z1, err := CompressSLPK(bin1, 1)
	if err != nil {
		t.Fatalf("CompressSLPK(W=1): %v", err)
	}
	z4, err := CompressSLPK(bin1, 4)
	if err != nil {
		t.Fatalf("CompressSLPK(W=4): %v", err)
	}
	if !bytes.Equal(z1, z4) {
		t.Fatalf("CompressSLPK non-deterministic between W=1 (%d B) and W=4 (%d B)", len(z1), len(z4))
	}
	binBack, err := zstdwrap.DecompressConcatParallel(nil, z4, 4)
	if err != nil || !bytes.Equal(binBack, bin1) {
		t.Fatalf("DecompressConcatParallel(CompressSLPK) failed: err=%v", err)
	}
	var streamed bytes.Buffer
	if err := DecodeToWriter(binBack, &streamed, Options{Workers: 4}); err != nil {
		t.Fatalf("DecodeToWriter: %v", err)
	}
	if !bytes.Equal(streamed.Bytes(), rawJSON) {
		t.Fatalf("DecodeToWriter mismatch: len %d vs %d", streamed.Len(), len(rawJSON))
	}
}

func TestV2AdversarialGeneralityRoundtrip(t *testing.T) {
	// Stress-test every v2 stateful predictor with adversarial violations:
	// 1. Violated SOL conservation-of-mass (rent/rewards/minted lamports)
	// 2. Violated SPL conservation-of-mass (mint/burn without matching counterparty)
	// 3. Mint metadata conflict (same mint switches decimals 6->9 and programId Tokenkeg->Token22!)
	// 4. Token account re-use with changed owner/mint across txs
	// 5. Mutated LUT slot conflict (same (LUT, slot) resolves to a different pubkey in tx 2!)
	// 6. LUT slot count mismatch (len(slots) != count(source==lookupTable))
	// 7. Duplicate pubkey inside one tx's accountKeys
	// 8. Empty block (transactions: []) + non-contiguous block slots
	sig1 := EncodeBase58String(bytes.Repeat([]byte{0x41}, 64))
	sig2 := EncodeBase58String(bytes.Repeat([]byte{0x42}, 64))
	sig3 := EncodeBase58String(bytes.Repeat([]byte{0x43}, 64))
	bh0 := EncodeBase58String(bytes.Repeat([]byte{0xB0}, 32))
	bh1 := EncodeBase58String(bytes.Repeat([]byte{0xB1}, 32))
	bh2 := EncodeBase58String(bytes.Repeat([]byte{0xB2}, 32))
	bh3 := EncodeBase58String(bytes.Repeat([]byte{0xB3}, 32))
	pkA := EncodeBase58String(bytes.Repeat([]byte{0x11}, 32))
	pkB := EncodeBase58String(bytes.Repeat([]byte{0x12}, 32))
	pkC := EncodeBase58String(bytes.Repeat([]byte{0x13}, 32))
	pkMint := EncodeBase58String(bytes.Repeat([]byte{0x14}, 32))
	pkLUT := EncodeBase58String(bytes.Repeat([]byte{0x15}, 32))
	pkCustomProg := EncodeBase58String(bytes.Repeat([]byte{0x16}, 32))

	// Block 0: Tx0 populates LUT(pkLUT,0)->pkB, mint(pkMint)->(dec=6,Tokenkeg), TA(pkB)
	//          Tx1 mutates LUT(pkLUT,0)->pkC, mutates mint(pkMint)->(dec=9,pkCustomProg), violates SOL & SPL conservation, has duplicate pkA!
	block0 := `{"blockHeight":1000,"blockNumber":2000,"blockTime":1700000000,"blockhash":"` + bh1 + `","parentSlot":1998,"previousBlockhash":"` + bh0 + `","transactions":[` +
		`{"meta":{"computeUnitsConsumed":100,"costUnits":1500,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[990000,1000,1],"postTokenBalances":[` +
		`{"accountIndex":1,"mint":"` + pkMint + `","owner":"` + pkA + `","programId":"` + StrTokenProgram + `","uiTokenAmount":{"amount":"500","decimals":6,"uiAmount":0.0005,"uiAmountString":"0.0005"}}` +
		`],"preBalances":[1000000,500,1],"preTokenBalances":[` +
		`{"accountIndex":1,"mint":"` + pkMint + `","owner":"` + pkA + `","programId":"` + StrTokenProgram + `","uiTokenAmount":{"amount":"100","decimals":6,"uiAmount":0.0001,"uiAmountString":"0.0001"}}` +
		`],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[` +
		`{"pubkey":"` + pkA + `","signer":true,"source":"transaction","writable":true},` +
		`{"pubkey":"` + pkB + `","signer":false,"source":"lookupTable","writable":true},` +
		`{"pubkey":"` + StrTokenProgram + `","signer":false,"source":"transaction","writable":false}` +
		`],"addressTableLookups":[{"accountKey":"` + pkLUT + `","readonlyIndexes":[],"writableIndexes":[0]}],"instructions":[` +
		`{"parsed":{"info":{"authority":"` + pkA + `","destination":"` + pkB + `","mint":"` + pkMint + `","source":"` + pkB + `","tokenAmount":{"amount":"400","decimals":6,"uiAmount":0.0004,"uiAmountString":"0.0004"}},"type":"transferChecked"},"program":"spl-token","programId":"` + StrTokenProgram + `","stackHeight":1}` +
		`],"recentBlockhash":"` + bh0 + `"},"signatures":["` + sig1 + `"]},"version":0},` +
		// Tx1: LUT conflict (pkLUT,0)->pkC, mint conflict (dec=9, custom prog), SOL conservation violated (+99999), duplicate pkA in accountKeys!
		`{"meta":{"computeUnitsConsumed":200,"costUnits":2000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[1099999,1099999,5000],"postTokenBalances":[` +
		`{"accountIndex":2,"mint":"` + pkMint + `","owner":"` + pkB + `","programId":"` + pkCustomProg + `","uiTokenAmount":{"amount":"999","decimals":9,"uiAmount":9.99e-7,"uiAmountString":"0.000000999"}}` +
		`],"preBalances":[990000,990000,1000],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[` +
		`{"pubkey":"` + pkA + `","signer":true,"source":"transaction","writable":true},` +
		`{"pubkey":"` + pkA + `","signer":false,"source":"transaction","writable":true},` +
		`{"pubkey":"` + pkC + `","signer":false,"source":"lookupTable","writable":true}` +
		`],"addressTableLookups":[{"accountKey":"` + pkLUT + `","readonlyIndexes":[],"writableIndexes":[0]}],"instructions":[],"recentBlockhash":"` + bh0 + `"},"signatures":["` + sig2 + `"]},"version":0}` +
		`]}`

	// Block 1: Empty block with non-contiguous blockNumber & non-matching previousBlockhash
	block1 := `{"blockHeight":1005,"blockNumber":2010,"blockTime":1700000010,"blockhash":"` + bh2 + `","parentSlot":2009,"previousBlockhash":"` + bh0 + `","transactions":[]}`

	// Block 2: LUT slot count mismatch (1 ATL slot, 2 lookupTable accountKeys) + huge balance near MaxUint64
	block2 := `{"blockHeight":1006,"blockNumber":2011,"blockTime":1700000011,"blockhash":"` + bh3 + `","parentSlot":2010,"previousBlockhash":"` + bh2 + `","transactions":[` +
		`{"meta":{"computeUnitsConsumed":300,"costUnits":3000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[18446744073709551000,500,600],"postTokenBalances":[],"preBalances":[18446744073709551615,500,600],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[` +
		`{"pubkey":"` + pkA + `","signer":true,"source":"transaction","writable":true},` +
		`{"pubkey":"` + pkB + `","signer":false,"source":"lookupTable","writable":false},` +
		`{"pubkey":"` + pkC + `","signer":false,"source":"lookupTable","writable":false}` +
		`],"addressTableLookups":[{"accountKey":"` + pkLUT + `","readonlyIndexes":[0],"writableIndexes":[]}],"instructions":[],"recentBlockhash":"` + bh2 + `"},"signatures":["` + sig3 + `"]},"version":0}` +
		`]}`

	rawJSON := []byte("[" + block0 + "\n," + block1 + "\n," + block2 + "\n]")
	bin, err := Encode(rawJSON, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Encode adversarial: %v", err)
	}
	got, err := Decode(bin, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Decode adversarial: %v", err)
	}
	if !bytes.Equal(got, rawJSON) {
		t.Fatalf("Adversarial roundtrip mismatch:\nWANT: %s\nGOT:  %s", string(rawJSON), string(got))
	}
}

func TestV3AdversarialRawAndPhase2B(t *testing.T) {
	// Tests ALL v3 transforms and edge cases:
	// - 40 txs triggering 4C-4g SmartFields (M2/M3/M4) with Anchor emit_cpi! 16B disc, embedded 32B PKs
	//   (txAK hit, globalDict hit, embDict hit, raw 32B miss, all-zero [0;32]), blockTime delta,
	//   uint64 MaxUint64 wraparound, txMeta pool hits, 5I constant-PK slot pred + tuple dict, empty accounts[]
	// - ComputeBudget priority-fee prediction exact match AND mismatch
	// - isParsed exceptions in BOTH directions (SystemProgram emitting raw + custom program emitting parsed)
	// - progIdx >= 63 (65 accountKeys in one tx!)
	// - rbhAge > 254 (260 blocks!) + external blockhash
	pkCustom := EncodeBase58String(bytes.Repeat([]byte{0x55}, 32))
	pkUser := EncodeBase58String(bytes.Repeat([]byte{0x56}, 32))
	pkMint := EncodeBase58String(bytes.Repeat([]byte{0x57}, 32))
	pkGlbOnly := EncodeBase58String(bytes.Repeat([]byte{0x58}, 32))
	embRepeat := bytes.Repeat([]byte{0x99}, 32)
	extBH := EncodeBase58String(bytes.Repeat([]byte{0xEE}, 32))

	// ComputeBudget SetComputeUnitLimit(300000) + SetComputeUnitPrice(100000)
	cbLimBytes := make([]byte, 5)
	cbLimBytes[0] = 2
	binary.LittleEndian.PutUint32(cbLimBytes[1:], 300000)
	cbLimB58 := EncodeBase58String(cbLimBytes)

	cbPriceBytes := make([]byte, 9)
	cbPriceBytes[0] = 3
	binary.LittleEndian.PutUint64(cbPriceBytes[1:], 100000)
	cbPriceB58 := EncodeBase58String(cbPriceBytes)
	// Expected fee = 5000 + ceil(300000 * 100000 / 1e6) = 35000

	pkUserBytes, _ := DecodeBase5832([]byte(pkUser))
	pkGlbBytes, _ := DecodeBase5832([]byte(pkGlbOnly))

	// Build 260 blocks so block 259 can reference block 0 (rbhAge = 259 > 254!)
	bhs := make([]string, 261)
	for i := range bhs {
		var b [32]byte
		b[0] = 0x70
		binary.LittleEndian.PutUint32(b[1:], uint32(i+1))
		bhs[i] = EncodeBase58String(b[:])
	}

	var sb strings.Builder
	sb.WriteByte('[')
	sigCounter := uint32(1)
	nextSig := func() string {
		var s [64]byte
		s[0] = 0x33
		binary.LittleEndian.PutUint32(s[1:], sigCounter)
		sigCounter++
		return EncodeBase58String(s[:])
	}

	for bi := 0; bi < 260; bi++ {
		if bi > 0 {
			sb.WriteString("\n,")
		}
		fmt.Fprintf(&sb, `{"blockHeight":%d,"blockNumber":%d,"blockTime":%d,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[`,
			5000+bi, 6000+bi, 1700000000+bi, bhs[bi+1], 5999+bi, bhs[bi])

		if bi == 0 {
			// Emit 40 txs in block 0 to trigger 4C-4g SmartFields (rows>=32) & 5I (rows>=16)
			for ti := 0; ti < 40; ti++ {
				if ti > 0 {
					sb.WriteByte(',')
				}
				// Build 120-byte Anchor emit_cpi! event:
				// [0..16):  anchorEmitCPIDisc + eventDisc
				// [16..24): blockTime (1700000000)
				// [24..56): pkUser (txAK hit)
				// [56..88): varying 32B PK (txAK / glb / embRepeat / raw miss / zero32)
				// [88..96): valA = MaxUint64 - uint64(ti*10) (wraparound test!)
				// [96..104): valB = uint64(ti*7 + 100)
				// [104..112): valC = valA + valB (tests 3-col opAdd2 with uint64 wraparound!)
				// [112..120): postBal of pkUser (tests txMeta / opPKAcctDelta!)
				ev := make([]byte, 120)
				copy(ev[0:8], []byte{0xe4, 0x45, 0xa5, 0x2e, 0x51, 0xcb, 0x9a, 0x1d})
				copy(ev[8:16], []byte{1, 2, 3, 4, 5, 6, 7, 8})
				binary.LittleEndian.PutUint64(ev[16:24], uint64(1700000000+bi))
				copy(ev[24:56], pkUserBytes[:])
				switch ti % 5 {
				case 0:
					copy(ev[56:88], pkUserBytes[:])
				case 1:
					copy(ev[56:88], pkGlbBytes[:])
				case 2:
					copy(ev[56:88], embRepeat)
				case 3:
					ev[56] = 0xAB
					ev[57] = byte(ti)
				case 4:
					// all zero [0;32]
				}
				valA := math.MaxUint64 - uint64(ti*10)
				valB := uint64(ti*7 + 100)
				valC := valA + valB // wraps mod 2^64!
				fee := uint64(35000)
				if ti == 5 {
					fee = 35123 // deliberate ComputeBudget fee mismatch!
				}
				preU := uint64(10000000 - ti*50000)
				postU := preU - fee
				binary.LittleEndian.PutUint64(ev[88:96], valA)
				binary.LittleEndian.PutUint64(ev[96:104], valB)
				binary.LittleEndian.PutUint64(ev[104:112], valC)
				binary.LittleEndian.PutUint64(ev[112:120], postU)
				evB58 := EncodeBase58String(ev)

				extraAK := ""
				extraPre := ""
				extraPost := ""
				if ti == 0 {
					// Put pkGlbOnly into block 0 tx 0 so it's in global pubkeyDict (not in later txs' AKs)
					extraAK = `,{"pubkey":"` + pkGlbOnly + `","signer":false,"source":"transaction","writable":false}`
					extraPre = `,1`
					extraPost = `,1`
				}
				rbh := extBH
				if ti%2 == 1 {
					rbh = bhs[0]
				}
				fmt.Fprintf(&sb, `{"meta":{"computeUnitsConsumed":5000,"costUnits":7111,"err":null,"fee":%d,"innerInstructions":[{"index":2,"instructions":[{"accounts":["%s","%s"],"data":"%s","programId":"%s","stackHeight":2}]}],"postBalances":[%d,1,1,1%s],"postTokenBalances":[],"preBalances":[%d,1,1,1%s],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}%s],"instructions":[{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":["%s","%s"],"data":"%s","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
					fee, pkUser, pkMint, evB58, pkCustom,
					postU, extraPost, preU, extraPre,
					pkUser, StrComputeBudgetProgram, pkCustom, pkMint, extraAK,
					cbLimB58, StrComputeBudgetProgram,
					cbPriceB58, StrComputeBudgetProgram,
					pkUser, pkMint, EncodeBase58String([]byte{byte(ti)}), pkCustom,
					rbh, nextSig(),
				)
			}
		} else if bi == 259 {
			// Stress tx at block 259:
			// - rbhAge = 259 > 254 (uses rbhAge=255 in-file slot index!)
			// - 66 accountKeys (programId at index 64 >= 63 -> IL3 escape!)
			// - isParsed exceptions in BOTH directions:
			//   1) SystemProgram emitting RAW unparsed instruction (with empty data "")
			//   2) Custom program at index 64 emitting PARSED instruction!
			var aks []string
			var bals []string
			aks = append(aks, fmt.Sprintf(`{"pubkey":"%s","signer":true,"source":"transaction","writable":true}`, pkUser))
			bals = append(bals, "100000")
			for k := 1; k < 64; k++ {
				var kpk [32]byte
				kpk[0] = 0x60
				kpk[1] = byte(k)
				aks = append(aks, fmt.Sprintf(`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`, EncodeBase58String(kpk[:])))
				bals = append(bals, "1")
			}
			aks = append(aks, fmt.Sprintf(`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`, pkCustom))
			bals = append(bals, "1")
			aks = append(aks, fmt.Sprintf(`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`, StrSystemProgram))
			bals = append(bals, "1")

			postBals := append([]string(nil), bals...)
			postBals[0] = "95000"
			fmt.Fprintf(&sb, `{"meta":{"computeUnitsConsumed":1000,"costUnits":2000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[%s],"postTokenBalances":[],"preBalances":[%s],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[%s],"instructions":[{"accounts":[],"data":"","programId":"%s","stackHeight":1},{"parsed":{"info":{"x":42},"type":"customOp"},"program":"custom-prog","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
				strings.Join(postBals, ","), strings.Join(bals, ","), strings.Join(aks, ","),
				StrSystemProgram, pkCustom, bhs[1], nextSig(),
			)
		}
		sb.WriteString(`]}`)
	}
	sb.WriteString("\n]")
	rawJSON := []byte(sb.String())

	bin1, err := Encode(rawJSON, Options{Workers: 1})
	if err != nil {
		t.Fatalf("v3 Encode(W=1): %v", err)
	}
	bin8, err := Encode(rawJSON, Options{Workers: 8})
	if err != nil {
		t.Fatalf("v3 Encode(W=8): %v", err)
	}
	if !bytes.Equal(bin1, bin8) {
		t.Fatalf("v3 Encode not deterministic between W=1 (%d B) and W=8 (%d B)", len(bin1), len(bin8))
	}
	got, err := Decode(bin8, Options{Workers: 8})
	if err != nil {
		t.Fatalf("v3 Decode: %v", err)
	}
	if !bytes.Equal(got, rawJSON) {
		minL := min(len(got), len(rawJSON))
		diff := -1
		for i := 0; i < minL; i++ {
			if got[i] != rawJSON[i] {
				diff = i
				break
			}
		}
		t.Fatalf("v3 adversarial mismatch at byte %d (got len=%d want=%d)", diff, len(got), len(rawJSON))
	}
}

func TestKeyOrderPermutationCodec(t *testing.T) {
	// Exhaustively test every permutation of k=2..5 (both with goBase and nil goBase)
	var genPerms func(k int) [][]uint8
	genPerms = func(k int) [][]uint8 {
		if k == 1 {
			return [][]uint8{{0}}
		}
		sub := genPerms(k - 1)
		var res [][]uint8
		for _, p := range sub {
			for pos := 0; pos < k; pos++ {
				q := make([]uint8, k)
				copy(q, p[:pos])
				q[pos] = uint8(k - 1)
				copy(q[pos+1:], p[pos:])
				res = append(res, q)
			}
		}
		return res
	}

	bases := [][]uint8{nil, GoBaseTr, GoBaseTx, GoBaseAK, GoBaseMsg5}
	for k := 2; k <= 5; k++ {
		perms := genPerms(k)
		for _, gb := range [][]uint8{nil, bases[k-1]} {
			var out [8]uint8
			for _, perm := range perms {
				code := EncodeKeyOrder(perm, gb)
				if code > 255 {
					t.Fatalf("k=%d code %d overflows uint8 for perm %v", k, code, perm)
				}
				DecodeKeyOrder(code, k, gb, out[:k])
				if !bytes.Equal(out[:k], perm) {
					t.Fatalf("k=%d gb=%v code=%d: got %v want %v", k, gb, code, out[:k], perm)
				}
			}
		}
	}

	// Test k=7 (Block) cyclic rotations + arbitrary reversed/shuffled permutations
	blockPerms := [][]uint8{
		{0, 1, 2, 3, 4, 5, 6},
		{6, 5, 4, 3, 2, 1, 0},
		{2, 0, 1, 5, 3, 4, 6},
		{5, 3, 4, 6, 2, 0, 1},
		{3, 1, 6, 0, 4, 2, 5},
	}
	var out7 [7]uint8
	for _, perm := range blockPerms {
		code := EncodeKeyOrder(perm, GoBaseBlock)
		DecodeKeyOrder(code, 7, GoBaseBlock, out7[:])
		if !bytes.Equal(out7[:], perm) {
			t.Fatalf("Block perm mismatch: code=%d got=%v want=%v", code, out7, perm)
		}
	}

	// Test EncodeMetaOrder / DecodeMetaOrder across ASCII-sorted, 2-bucket Go-map splits, and arbitrary escapes
	metaCases := []struct {
		hasRD bool
		perm  []uint8
	}{
		{false, []uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 11}},
		{true, []uint8{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
		{false, []uint8{2, 11, 3, 7, 5, 4, 8, 6, 10, 0, 1}},
		{true, []uint8{3, 7, 5, 4, 8, 6, 10, 0, 1, 9, 2, 11}},
		// Non-trivial 2-bucket split with non-zero rotations on BOTH buckets (tests rA/rB sign!)
		{true, []uint8{5, 4, 10, 2, 11, 3, 7, 8, 6, 0, 1, 9}},
		{false, []uint8{10, 0, 2, 11, 3, 6, 1, 7, 5, 4, 8}},
		// Arbitrary reversed permutation (forces MetaEsc)
		{true, []uint8{11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}},
		{false, []uint8{11, 10, 8, 7, 6, 5, 4, 3, 2, 1, 0}},
	}
	for _, mc := range metaCases {
		mo, isEsc := EncodeMetaOrder(mc.perm, mc.hasRD)
		var esc [12]uint8
		if isEsc {
			copy(esc[:], mc.perm)
		}
		var got [12]uint8
		n := DecodeMetaOrder(mo, mc.hasRD, &esc, &got)
		if n != len(mc.perm) || !bytes.Equal(got[:n], mc.perm) {
			t.Fatalf("MetaOrder mismatch hasRD=%v mo=%x esc=%v: got %v want %v", mc.hasRD, mo, isEsc, got[:n], mc.perm)
		}
	}
}

func TestV8RandomizedKeyOrderAndV1TxConfig(t *testing.T) {
	sig1 := EncodeBase58String(bytes.Repeat([]byte{0x71}, 64))
	sig2 := EncodeBase58String(bytes.Repeat([]byte{0x72}, 64))
	bh0 := EncodeBase58String(bytes.Repeat([]byte{0xC0}, 32))
	bh1 := EncodeBase58String(bytes.Repeat([]byte{0xC1}, 32))
	pkUser := EncodeBase58String(bytes.Repeat([]byte{0x21}, 32))
	pkMint := EncodeBase58String(bytes.Repeat([]byte{0x22}, 32))
	pkATA := EncodeBase58String(bytes.Repeat([]byte{0x23}, 32))
	pkDest := EncodeBase58String(bytes.Repeat([]byte{0x24}, 32))
	pkLUT := EncodeBase58String(bytes.Repeat([]byte{0x25}, 32))

	// Single-line compact JSON with randomized Go-map key order on EVERY object,
	// Solana version: 1 + message.transactionConfig (null & non-null fields),
	// TokenBalance with omitted programId, and PTATACreate + PTTransferChecked with shuffled info & tokenAmount keys.
	txV1 := `{"version":1,"transaction":{"signatures":["` + sig1 + `"],"message":{"recentBlockhash":"` + bh0 + `","transactionConfig":{"priorityFee":25000,"computeUnitLimit":300000,"loadedAccountsDataSizeLimit":null,"heapSize":65536},"accountKeys":[{"writable":true,"pubkey":"` + pkUser + `","source":"transaction","signer":true},{"source":"transaction","pubkey":"` + pkATA + `","writable":true,"signer":false},{"pubkey":"` + pkDest + `","writable":true,"signer":false,"source":"lookupTable"},{"signer":false,"source":"transaction","writable":false,"pubkey":"` + StrTokenProgram + `"},{"pubkey":"` + StrATAProgram + `","signer":false,"source":"transaction","writable":false},{"pubkey":"` + StrSystemProgram + `","signer":false,"source":"transaction","writable":false}],"addressTableLookups":[{"writableIndexes":[0],"accountKey":"` + pkLUT + `","readonlyIndexes":[]}],"instructions":[{"stackHeight":1,"programId":"` + StrATAProgram + `","program":"spl-associated-token-account","parsed":{"type":"create","info":{"wallet":"` + pkUser + `","account":"` + pkATA + `","mint":"` + pkMint + `","source":"` + pkUser + `","systemProgram":"` + StrSystemProgram + `","tokenProgram":"` + StrTokenProgram + `"}}},{"program":"spl-token","parsed":{"info":{"tokenAmount":{"uiAmount":1.5,"decimals":6,"amount":"1500000","uiAmountString":"1.5"},"source":"` + pkATA + `","mint":"` + pkMint + `","destination":"` + pkDest + `","authority":"` + pkUser + `"},"type":"transferChecked"},"programId":"` + StrTokenProgram + `","stackHeight":1}]}},"meta":{"status":{"Ok":null},"fee":12500,"preBalances":[1000000,2039280,2039280,1,1,1],"postBalances":[987500,2039280,2039280,1,1,1],"innerInstructions":[{"instructions":[{"data":"","programId":"` + StrSystemProgram + `","accounts":["` + pkUser + `"],"stackHeight":2}],"index":0}],"preTokenBalances":[{"mint":"` + pkMint + `","accountIndex":1,"uiTokenAmount":{"uiAmountString":"2","uiAmount":2.0,"decimals":6,"amount":"2000000"},"owner":"` + pkUser + `"}],"postTokenBalances":[{"uiTokenAmount":{"decimals":6,"uiAmount":0.5,"amount":"500000","uiAmountString":"0.5"},"programId":"` + StrTokenProgram + `","owner":"` + pkUser + `","mint":"` + pkMint + `","accountIndex":1}],"rewards":null,"computeUnitsConsumed":15000,"costUnits":18000,"returnData":{"programId":"` + StrSystemProgram + `","data":["AQID","base64"]},"err":null}}`

	txV1NoATL := `{"transaction":{"message":{"instructions":[],"transactionConfig":{"heapSize":null,"priorityFee":null,"computeUnitLimit":null,"loadedAccountsDataSizeLimit":32768},"accountKeys":[{"pubkey":"` + pkUser + `","writable":true,"signer":true,"source":"transaction"}],"recentBlockhash":"` + bh0 + `"},"signatures":["` + sig2 + `"]},"version":1,"meta":{"err":null,"costUnits":1200,"computeUnitsConsumed":450,"rewards":null,"preTokenBalances":[],"postTokenBalances":[],"innerInstructions":[],"postBalances":[995000],"preBalances":[1000000],"fee":5000,"status":{"Ok":null}}}`

	blk := `{"blockTime":1770000000,"blockHeight":476497000,"blockNumber":476497001,"previousBlockhash":"` + bh0 + `","blockhash":"` + bh1 + `","parentSlot":476497000,"transactions":[` + txV1 + `,` + txV1NoATL + `]}`
	rawJSON := []byte("[" + blk + "]")

	bin1, err := Encode(rawJSON, Options{Workers: 1})
	if err != nil {
		t.Fatalf("Encode(W=1): %v", err)
	}
	bin8, err := Encode(rawJSON, Options{Workers: 8})
	if err != nil {
		t.Fatalf("Encode(W=8): %v", err)
	}
	if !bytes.Equal(bin1, bin8) {
		t.Fatalf("v8 randomized key-order non-deterministic: W=1=%d vs W=8=%d", len(bin1), len(bin8))
	}

	// Verify EncodeReader and EncodeFile produce byte-identical SLPK v8 binary
	binR, err := EncodeReader(bytes.NewReader(rawJSON), Options{Workers: 4})
	if err != nil {
		t.Fatalf("EncodeReader: %v", err)
	}
	if !bytes.Equal(bin1, binR) {
		t.Fatalf("EncodeReader mismatch vs Encode: %d vs %d", len(binR), len(bin1))
	}
	tmpPath := filepath.Join(t.TempDir(), "v8_test.json")
	if err := os.WriteFile(tmpPath, rawJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	binF, err := EncodeFile(tmpPath, Options{Workers: 4})
	if err != nil {
		t.Fatalf("EncodeFile: %v", err)
	}
	if !bytes.Equal(bin1, binF) {
		t.Fatalf("EncodeFile mismatch vs Encode: %d vs %d", len(binF), len(bin1))
	}

	// Verify Decode & DecodeToWriter produce 100% byte-exact original JSON
	got, err := Decode(bin8, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(got, rawJSON) {
		t.Fatalf("v8 randomized key-order Decode mismatch:\nWANT: %s\nGOT:  %s", string(rawJSON), string(got))
	}
	var streamed bytes.Buffer
	if err := DecodeToWriter(bin8, &streamed, Options{Workers: 4}); err != nil {
		t.Fatalf("DecodeToWriter: %v", err)
	}
	if !bytes.Equal(streamed.Bytes(), rawJSON) {
		t.Fatalf("v8 DecodeToWriter mismatch")
	}

	// Verify streaming CompressSLPKToWriter (CanonMF parity with CompressSLPK) + CompressSLPKStream + DecompressStreamToWriter
	var zBuf bytes.Buffer
	compN, err := CompressSLPKToWriter(&zBuf, bin8, DefaultStreamZstdConfig(4, zstdwrap.DefaultWindowLog, true))
	if err != nil {
		t.Fatalf("CompressSLPKToWriter: %v", err)
	}
	if compN != int64(zBuf.Len()) || compN <= 0 {
		t.Fatalf("CompressSLPKToWriter written=%d buf=%d", compN, zBuf.Len())
	}
	zCanon, err := CompressSLPK(bin8, 4)
	if err != nil {
		t.Fatalf("CompressSLPK: %v", err)
	}
	if !bytes.Equal(zBuf.Bytes(), zCanon) {
		t.Fatalf("CompressSLPKToWriter mismatch vs CompressSLPK: %d vs %d bytes", zBuf.Len(), len(zCanon))
	}
	hdr, err := zstdwrap.InspectFrameHeader(zBuf.Bytes())
	if err != nil || !hdr.HasChecksum || !hdr.ContentSizeKnown || hdr.ContentSize != uint64(len(bin8)) {
		t.Fatalf("unexpected streaming frame header: %+v err=%v", hdr, err)
	}
	var decStream bytes.Buffer
	if err := DecompressStreamToWriter(bytes.NewReader(zBuf.Bytes()), &decStream, Options{Workers: 4}); err != nil {
		t.Fatalf("DecompressStreamToWriter: %v", err)
	}
	if !bytes.Equal(decStream.Bytes(), rawJSON) {
		t.Fatalf("DecompressStreamToWriter mismatch: len %d vs %d", decStream.Len(), len(rawJSON))
	}

	// Verify multi-frame CanonMF parity between CompressSLPK and CompressSLPKToWriter on >256 KiB container
	// (using a synthetic container large enough to trigger multi-frame section partitioning).
	var bigRaw bytes.Buffer
	bigRaw.WriteByte('[')
	for i := 0; i < 160; i++ {
		if i > 0 {
			bigRaw.WriteByte(',')
		}
		bigRaw.WriteString(blk)
	}
	bigRaw.WriteByte(']')
	bigBin, err := Encode(bigRaw.Bytes(), Options{Workers: 4})
	if err != nil {
		t.Fatalf("Encode big: %v", err)
	}
	bigCanon, err := CompressSLPK(bigBin, 4)
	if err != nil {
		t.Fatalf("CompressSLPK big: %v", err)
	}
	var bigStream bytes.Buffer
	bigN, err := CompressSLPKToWriter(&bigStream, bigBin, DefaultStreamZstdConfig(4, zstdwrap.DefaultWindowLog, true))
	if err != nil {
		t.Fatalf("CompressSLPKToWriter big: %v", err)
	}
	if bigN != int64(bigStream.Len()) || !bytes.Equal(bigStream.Bytes(), bigCanon) {
		t.Fatalf("CompressSLPKToWriter big mismatch vs CompressSLPK: %d vs %d", bigStream.Len(), len(bigCanon))
	}
	var bigDec bytes.Buffer
	if err := DecompressStreamToWriter(bytes.NewReader(bigStream.Bytes()), &bigDec, Options{Workers: 4}); err != nil {
		t.Fatalf("DecompressStreamToWriter big: %v", err)
	}
	if !bytes.Equal(bigDec.Bytes(), bigRaw.Bytes()) {
		t.Fatalf("DecompressStreamToWriter big roundtrip mismatch")
	}

	// Verify CompressSLPKStream with --long=28 (256 MiB window) roundtrips via DecompressStreamToWriter
	var z28 bytes.Buffer
	cfg28 := DefaultStreamZstdConfig(1, 28, true)
	if _, err := CompressSLPKStream(&z28, bytes.NewReader(bin8), cfg28); err != nil {
		t.Fatalf("CompressSLPKStream(long=28): %v", err)
	}
	hdr28, err := zstdwrap.InspectFrameHeader(z28.Bytes())
	if err != nil || !hdr28.HasChecksum || hdr28.WindowSize != (1<<28) {
		t.Fatalf("unexpected long=28 header: %+v err=%v", hdr28, err)
	}
	var dec28 bytes.Buffer
	if err := DecompressStreamToWriter(bytes.NewReader(z28.Bytes()), &dec28, Options{Workers: 2}); err != nil {
		t.Fatalf("DecompressStreamToWriter(long=28): %v", err)
	}
	if !bytes.Equal(dec28.Bytes(), rawJSON) {
		t.Fatalf("DecompressStreamToWriter(long=28) mismatch")
	}

	// Flip 1 bit in XXH64 checksum -> DecompressStreamToWriter MUST reject
	bad := append([]byte(nil), zBuf.Bytes()...)
	bad[len(bad)-1] ^= 0x01
	var badOut bytes.Buffer
	if err := DecompressStreamToWriter(bytes.NewReader(bad), &badOut, Options{Workers: 2}); err == nil {
		t.Fatalf("expected DecompressStreamToWriter to reject 1-bit checksum corruption")
	}
}

func TestHybridU64I64EdgePowersOf10(t *testing.T) {
	uVals := []uint64{
		0, 1, 10, 1000, 1_000_000, 1_000_000_000,
		1_000_000_000_000_000_000,
		10_000_000_000_000_000_000, // 10^19 (k=19, L=1)
		18_000_000_000_000_000_000,
		math.MaxUint64,
		math.MaxUint64 - 1,
	}
	meta, pay := EncodeHybridU64(uVals)
	gotU, err := DecodeHybridU64(meta, pay)
	if err != nil {
		t.Fatalf("DecodeHybridU64 failed: %v", err)
	}
	if len(gotU) != len(uVals) {
		t.Fatalf("DecodeHybridU64 len=%d want %d", len(gotU), len(uVals))
	}
	for i := range uVals {
		if gotU[i] != uVals[i] {
			t.Fatalf("DecodeHybridU64[%d] = %d, want %d", i, gotU[i], uVals[i])
		}
	}

	iVals := []int64{
		0, 1, -1, 6960, -6960, 1_000_000_000_000_000_000, -1_000_000_000_000_000_000,
		math.MaxInt64, math.MinInt64, math.MinInt64 + 1,
	}
	for _, useRent := range []bool{false, true} {
		im, ip := EncodeHybridI64(iVals, useRent)
		gotI, err := DecodeHybridI64(im, ip)
		if err != nil {
			t.Fatalf("DecodeHybridI64(useRent=%v) failed: %v", useRent, err)
		}
		if len(gotI) != len(iVals) {
			t.Fatalf("DecodeHybridI64(useRent=%v) len=%d want %d", useRent, len(gotI), len(iVals))
		}
		for i := range iVals {
			if gotI[i] != iVals[i] {
				t.Fatalf("DecodeHybridI64(useRent=%v)[%d] = %d, want %d", useRent, i, gotI[i], iVals[i])
			}
		}
	}
}

func TestNumRewardPartitionsNativeZeroFallback(t *testing.T) {
	bh0 := EncodeBase58String(bytes.Repeat([]byte{0x41}, 32))
	bh1 := EncodeBase58String(bytes.Repeat([]byte{0x42}, 32))
	bh2 := EncodeBase58String(bytes.Repeat([]byte{0x43}, 32))
	bh3 := EncodeBase58String(bytes.Repeat([]byte{0x44}, 32))
	bh4 := EncodeBase58String(bytes.Repeat([]byte{0x45}, 32))

	// Exercise numRewardPartitions at beginning (pos=0), middle (pos=3), near-end (pos=6, real mainnet), and end (pos=7).
	raw := []byte("[" +
		fmt.Sprintf(`{"numRewardPartitions":298,"blockHeight":412220870,"blockNumber":434160000,"blockTime":1784576644,"blockhash":"%s","parentSlot":434159999,"previousBlockhash":"%s","transactions":[]}`, bh1, bh0) + "," +
		fmt.Sprintf(`{"blockHeight":412220871,"blockNumber":434160001,"previousBlockhash":"%s","numRewardPartitions":0,"blockhash":"%s","parentSlot":434160000,"transactions":[],"blockTime":1784576645}`, bh1, bh2) + "," +
		fmt.Sprintf(`{"blockHeight":412220872,"blockNumber":434160002,"previousBlockhash":"%s","blockhash":"%s","parentSlot":434160001,"transactions":[],"numRewardPartitions":4096,"blockTime":1784576646}`, bh2, bh3) + "," +
		fmt.Sprintf(`{"blockHeight":412220873,"blockNumber":434160003,"blockTime":1784576647,"blockhash":"%s","parentSlot":434160002,"previousBlockhash":"%s","transactions":[],"numRewardPartitions":18446744073709551615}`, bh4, bh3) +
		"]")

	bin, err := Encode(raw, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	ci, err := InspectSections(bin)
	if err != nil {
		t.Fatalf("InspectSections: %v", err)
	}
	for _, s := range ci.Sections {
		if s.ID == SecFraming {
			_, rFB, err := DecodeFramingAndFallbacks(s.Data)
			if err != nil {
				t.Fatalf("DecodeFramingAndFallbacks: %v", err)
			}
			if rFB.Remaining() != 0 {
				t.Fatalf("expected 0 fallback bytes for numRewardPartitions blocks, got %d B", rFB.Remaining())
			}
		}
	}
	got, err := Decode(bin, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("roundtrip mismatch:\ngot:  %s\nwant: %s", string(got), string(raw))
	}
}

func TestPDA1SeedAlsoValidATAAcyclicLayering(t *testing.T) {
	// Reproduce mainnet bug where a pubkey S is BOTH:
	//  (a) a valid ATA of (owner, WSOL, TokenProgram), AND
	//  (b) used as the seed of a PumpFun bonding-curve PDA1 (rule=6) in the same archive.
	// Layering MUST keep S in Layer 0 Base (never Layer 2 ATA) so Layer 1 PDA1 resolves S's true GID.
	ownerPK := [32]byte{}
	for i := range ownerPK {
		ownerPK[i] = byte(0x31 + i)
	}
	ataPK := deriveATABump(ownerPK, PKWSOLMint, 0, 255)
	pdaFromATA := derivePDA1Bump(6, ataPK, 255) // PumpFunBondingCurve(ataPK, bump=255)

	sig1 := EncodeBase58String(bytes.Repeat([]byte{0x55}, 64))
	bh0 := EncodeBase58String(bytes.Repeat([]byte{0x61}, 32))
	bh1 := EncodeBase58String(bytes.Repeat([]byte{0x62}, 32))
	ownerStr := EncodeBase58String(ownerPK[:])
	ataStr := EncodeBase58String(ataPK[:])
	pdaStr := EncodeBase58String(pdaFromATA[:])
	pumpFunProg := "6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P"

	tx := fmt.Sprintf(
		`{"meta":{"computeUnitsConsumed":500,"costUnits":1840,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1000000,1000000,1,1,1],"postTokenBalances":[],"preBalances":[1000000,1000000,1000000,1,1,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[`+
			`{"pubkey":"%s","signer":true,"source":"transaction","writable":true},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":true},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":true},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":false},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":false},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`+
			`],"instructions":[`+
			`{"parsed":{"info":{"destination":"%s","lamports":1,"source":"%s"},"type":"transfer"},"program":"system","programId":"%s","stackHeight":1}`+
			`],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
		ownerStr, ataStr, pdaStr, pumpFunProg, StrWSOLMint, StrTokenProgram,
		pdaStr, ownerStr, StrSystemProgram,
		bh0, sig1,
	)
	raw := []byte(fmt.Sprintf(
		`[{"blockHeight":100,"blockNumber":200,"blockTime":1700000000,"blockhash":"%s","parentSlot":199,"previousBlockhash":"%s","transactions":[%s]}]`,
		bh1, bh0, tx,
	))

	bin, err := Encode(raw, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := Decode(bin, Options{Workers: 4})
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("ATA-as-PDA1-seed roundtrip mismatch:\ngot:  %s\nwant: %s", string(got), string(raw))
	}
}
