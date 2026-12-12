package zstdwrap

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func TestVersionAndParams(t *testing.T) {
	vStr, vNum := Version()
	if vStr == "" || vNum < 10500 {
		t.Fatalf("unexpected libzstd version: %q (%d)", vStr, vNum)
	}
	p := ResolveParams(TargetLevel, TargetStrategy, 1<<30)
	if p.Strategy != StrategyLazy || p.WindowBytes > 4<<20 {
		t.Fatalf("unexpected lazy15 params: %+v", p)
	}

	def := DefaultLazy15Config()
	if def.Level != TargetLevel || def.Strategy != StrategyLazy || !def.Checksum || !def.Long || def.WindowLog != DefaultWindowLog {
		t.Fatalf("unexpected DefaultLazy15Config: %+v", def)
	}
	req, err := InspectConfiguredParams(def)
	if err != nil {
		t.Fatalf("InspectConfiguredParams failed: %v", err)
	}
	if req.Level != TargetLevel || req.Strategy != StrategyLazy || req.NbWorkers != 0 || !req.Checksum || !req.Long || req.WindowLog != DefaultWindowLog {
		t.Fatalf("unexpected configured params: %+v", req)
	}

	// Verify disabling Checksum and Long works when explicitly requested.
	cfgOff := Config{Level: TargetLevel, Strategy: StrategyLazy, Checksum: false, Long: false, WindowLog: 0}
	reqOff, err := InspectConfiguredParams(cfgOff)
	if err != nil {
		t.Fatalf("InspectConfiguredParams(off) failed: %v", err)
	}
	if reqOff.Checksum || reqOff.Long {
		t.Fatalf("expected checksum=false long=false, got %+v", reqOff)
	}
}

func TestCompressLazy15AndMultiFrameRoundtrip(t *testing.T) {
	comp := bytes.Repeat([]byte(`{"pubkey":"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA","amount":123456},`), 8000)
	rnd := make([]byte, 256*1024+13)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	tail := bytes.Repeat([]byte("solpack-v11-frame-tail!"), 4096)

	chunks := [][]byte{comp, comp[:65536], tail, rnd}
	var want []byte
	for _, c := range chunks {
		want = append(want, c...)
	}

	z1, err := CompressFrames(chunks, 1)
	if err != nil {
		t.Fatalf("CompressFrames(W=1): %v", err)
	}
	z32, err := CompressFrames(chunks, 32)
	if err != nil {
		t.Fatalf("CompressFrames(W=32): %v", err)
	}
	if !bytes.Equal(z1, z32) {
		t.Fatalf("CompressFrames determinism failed: W=1 len=%d vs W=32 len=%d", len(z1), len(z32))
	}
	nf, err := CountFrames(z32)
	if err != nil || nf != len(chunks) {
		t.Fatalf("CountFrames got (%d, %v), want %d", nf, err, len(chunks))
	}

	// Every frame in CompressFrames must have XXH64 checksum enabled.
	hdrs, err := InspectAllFrameHeaders(z32)
	if err != nil {
		t.Fatalf("InspectAllFrameHeaders: %v", err)
	}
	if len(hdrs) != len(chunks) {
		t.Fatalf("InspectAllFrameHeaders len=%d, want %d", len(hdrs), len(chunks))
	}
	for i, h := range hdrs {
		if !h.HasChecksum {
			t.Fatalf("frame %d missing checksum flag: %+v", i, h)
		}
		if !h.ContentSizeKnown {
			t.Fatalf("frame %d missing content size: %+v", i, h)
		}
	}

	// Verify DecompressConcatParallel, NewStreamReader, and DataDog/zstd.NewReader.
	gotPar, err := DecompressConcatParallel(nil, z32, 32)
	if err != nil || !bytes.Equal(gotPar, want) {
		t.Fatalf("DecompressConcatParallel mismatch: err=%v len=%d vs %d", err, len(gotPar), len(want))
	}
	sr, err := NewStreamReader(bytes.NewReader(z32))
	if err != nil {
		t.Fatalf("NewStreamReader: %v", err)
	}
	gotSR, err := io.ReadAll(sr)
	_ = sr.Close()
	if err != nil || !bytes.Equal(gotSR, want) {
		t.Fatalf("StreamReader mismatch: err=%v len=%d vs %d", err, len(gotSR), len(want))
	}
	r := NewReader(bytes.NewReader(z32))
	gotDD, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(gotDD, want) {
		t.Fatalf("DataDog NewReader mismatch: err=%v len=%d vs %d", err, len(gotDD), len(want))
	}
}

func TestCompressFramesTinyTailDataDogCompat(t *testing.T) {
	comp := bytes.Repeat([]byte(`{"pubkey":"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA","amount":123456},`), 8000)
	rnd := make([]byte, 256*1024+13)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	tiny := []byte("tiny-tail")
	chunks := [][]byte{comp, rnd, comp[:65536], tiny}
	var want []byte
	for _, c := range chunks {
		want = append(want, c...)
	}
	z1, err := CompressFrames(chunks, 1)
	if err != nil {
		t.Fatalf("CompressFrames(W=1): %v", err)
	}
	z32, err := CompressFrames(chunks, 32)
	if err != nil {
		t.Fatalf("CompressFrames(W=32): %v", err)
	}
	if !bytes.Equal(z1, z32) {
		t.Fatalf("tiny-tail determinism mismatch")
	}
	gotPar, err := DecompressConcatParallel(nil, z32, 32)
	if err != nil || !bytes.Equal(gotPar, want) {
		t.Fatalf("DecompressConcatParallel mismatch: err=%v len=%d vs %d", err, len(gotPar), len(want))
	}
	r := NewReader(bytes.NewReader(z32))
	gotDD, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(gotDD, want) {
		t.Fatalf("DataDog NewReader tiny-tail mismatch: err=%v len=%d vs %d", err, len(gotDD), len(want))
	}
}

func TestStreamWriterReaderAndCompressBytesToWriter(t *testing.T) {
	payload := bytes.Repeat([]byte(`{"slot":476497001,"fee":5000,"status":{"Ok":null},"sig":"5abcXYZ"},`), 5000)

	// 1. CompressBytesToWriter (pledged source size, single frame, checksum=true, default long=23)
	var buf bytes.Buffer
	n, err := CompressBytesToWriter(&buf, payload, DefaultLazy15Config())
	if err != nil {
		t.Fatalf("CompressBytesToWriter: %v", err)
	}
	if n != int64(buf.Len()) || n <= 0 {
		t.Fatalf("CompressBytesToWriter written=%d, buf.Len=%d", n, buf.Len())
	}
	hdr, err := InspectFrameHeader(buf.Bytes())
	if err != nil {
		t.Fatalf("InspectFrameHeader: %v", err)
	}
	if !hdr.HasChecksum || !hdr.ContentSizeKnown || hdr.ContentSize != uint64(len(payload)) {
		t.Fatalf("unexpected frame header: %+v (want checksum=true contentSize=%d)", hdr, len(payload))
	}

	// Decompress with StreamReader using tiny read chunks to stress buffering.
	sr, err := NewStreamReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("NewStreamReader: %v", err)
	}
	var got bytes.Buffer
	tmp := make([]byte, 137)
	for {
		rn, rerr := sr.Read(tmp)
		if rn > 0 {
			got.Write(tmp[:rn])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatalf("StreamReader.Read: %v", rerr)
		}
	}
	if err := sr.Close(); err != nil {
		t.Fatalf("StreamReader.Close: %v", err)
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("StreamReader mismatch: len %d vs %d", got.Len(), len(payload))
	}

	// 2. Empty payload roundtrip via CompressBytesToWriter
	var emptyBuf bytes.Buffer
	if _, err := CompressBytesToWriter(&emptyBuf, nil, DefaultLazy15Config()); err != nil {
		t.Fatalf("CompressBytesToWriter(empty): %v", err)
	}
	ehdr, err := InspectFrameHeader(emptyBuf.Bytes())
	if err != nil || !ehdr.HasChecksum || !ehdr.ContentSizeKnown || ehdr.ContentSize != 0 {
		t.Fatalf("unexpected empty frame header: %+v err=%v", ehdr, err)
	}
	gotEmpty, err := Decompress(nil, emptyBuf.Bytes())
	if err != nil || len(gotEmpty) != 0 {
		t.Fatalf("Decompress(empty): len=%d err=%v", len(gotEmpty), err)
	}

	// 3. StreamWriter explicit Flush + Close + CompressStream
	var swBuf bytes.Buffer
	sw, err := NewStreamWriter(&swBuf, DefaultLazy15Config())
	if err != nil {
		t.Fatalf("NewStreamWriter: %v", err)
	}
	if _, err := sw.Write(payload[:len(payload)/2]); err != nil {
		t.Fatalf("sw.Write(1): %v", err)
	}
	if err := sw.Flush(); err != nil {
		t.Fatalf("sw.Flush: %v", err)
	}
	if _, err := sw.Write(payload[len(payload)/2:]); err != nil {
		t.Fatalf("sw.Write(2): %v", err)
	}
	if err := sw.Close(); err != nil {
		t.Fatalf("sw.Close: %v", err)
	}
	got2, err := Decompress(nil, swBuf.Bytes())
	if err != nil || !bytes.Equal(got2, payload) {
		t.Fatalf("Decompress(StreamWriter+Flush): len=%d err=%v", len(got2), err)
	}

	// 4. Truncated stream must fail with unexpected EOF / error in StreamReader
	trunc := buf.Bytes()[:buf.Len()-5]
	srTrunc, err := NewStreamReader(bytes.NewReader(trunc))
	if err != nil {
		t.Fatalf("NewStreamReader(trunc): %v", err)
	}
	_, truncErr := io.ReadAll(srTrunc)
	_ = srTrunc.Close()
	if truncErr == nil {
		t.Fatalf("expected error on truncated stream, got nil")
	}
}

func TestOneBitPayloadAndChecksumCorruptionDetected(t *testing.T) {
	// Include both compressible and high-entropy data so payload bytes span multiple blocks.
	comp := bytes.Repeat([]byte(`{"pubkey":"11111111111111111111111111111111","lamports":9876543210}`), 1500)
	rnd := make([]byte, 32*1024)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	payload := append(comp, rnd...)

	var buf bytes.Buffer
	if _, err := CompressBytesToWriter(&buf, payload, DefaultLazy15Config()); err != nil {
		t.Fatalf("CompressBytesToWriter: %v", err)
	}
	zst := buf.Bytes()
	hdr, err := InspectFrameHeader(zst)
	if err != nil || !hdr.HasChecksum {
		t.Fatalf("expected valid frame with checksum, got hdr=%+v err=%v", hdr, err)
	}

	assertAllDecompressorsReject := func(label string, bad []byte) {
		t.Helper()
		if _, err := Decompress(nil, bad); err == nil {
			t.Errorf("%s: Decompress unexpectedly succeeded", label)
		}
		if _, err := DecompressConcatParallel(nil, bad, 4); err == nil {
			t.Errorf("%s: DecompressConcatParallel unexpectedly succeeded", label)
		}
		sr, err := NewStreamReader(bytes.NewReader(bad))
		if err != nil {
			t.Fatalf("%s: NewStreamReader init failed: %v", label, err)
		}
		_, srErr := io.ReadAll(sr)
		_ = sr.Close()
		if srErr == nil {
			t.Errorf("%s: NewStreamReader unexpectedly succeeded", label)
		}
		ddR := NewReader(bytes.NewReader(bad))
		_, ddErr := io.ReadAll(ddR)
		_ = ddR.Close()
		if ddErr == nil {
			t.Errorf("%s: DataDog/zstd.NewReader unexpectedly succeeded", label)
		}
	}

	// Case 1: Flip 1 single bit in the last 4 bytes (the XXH64 checksum epilogue).
	for delta := 1; delta <= 4; delta++ {
		badCsum := append([]byte(nil), zst...)
		badCsum[len(badCsum)-delta] ^= 0x01
		assertAllDecompressorsReject("1-bit checksum flip", badCsum)
	}

	// Case 2: Flip 1 single bit inside the compressed payload (mid-stream).
	badPay := append([]byte(nil), zst...)
	mid := len(badPay) / 2
	badPay[mid] ^= 0x04
	assertAllDecompressorsReject("1-bit payload flip (mid)", badPay)

	// Case 3: Flip 1 single bit inside the raw/incompressible tail block (near end, before 4-byte checksum).
	badTail := append([]byte(nil), zst...)
	badTail[len(badTail)-16] ^= 0x80
	assertAllDecompressorsReject("1-bit payload flip (raw block tail)", badTail)

	// Case 4: Multi-frame stream with 1-bit checksum flip in frame 2.
	zMF, err := CompressFrames([][]byte{comp, rnd}, 2)
	if err != nil {
		t.Fatalf("CompressFrames: %v", err)
	}
	badMF := append([]byte(nil), zMF...)
	badMF[len(badMF)-1] ^= 0x01
	assertAllDecompressorsReject("multi-frame frame-2 checksum flip", badMF)
}

func TestLong27AndLong28StreamingRoundtrip(t *testing.T) {
	// Construct a payload with repeated blocks separated by > 4 MiB so LDM actually spans > 4 MiB.
	block := bytes.Repeat([]byte("SOLANA-LDM-LONG-DISTANCE-MATCH-TEST-PAYLOAD-0123456789ABCDEF\n"), 4096) // ~244 KiB
	gap := make([]byte, 5<<20)                                                                            // 5 MiB random gap
	if _, err := rand.Read(gap); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 0, len(block)*2+len(gap))
	payload = append(payload, block...)
	payload = append(payload, gap...)
	payload = append(payload, block...)

	// 1. --long=27 (128 MiB window) via CompressStream (unknown FCS -> header encodes explicit 128 MiB window!)
	cfg27 := Config{
		Level:     TargetLevel,
		Strategy:  StrategyLazy,
		Checksum:  true,
		Long:      true,
		WindowLog: 27,
	}
	var buf27 bytes.Buffer
	if _, err := CompressStream(&buf27, bytes.NewReader(payload), cfg27); err != nil {
		t.Fatalf("CompressStream(long=27): %v", err)
	}
	hdr27, err := InspectFrameHeader(buf27.Bytes())
	if err != nil {
		t.Fatalf("InspectFrameHeader(long=27): %v", err)
	}
	if !hdr27.HasChecksum || hdr27.WindowSize != (1<<27) {
		t.Fatalf("long=27 header mismatch: %+v (want checksum=true, window=%d)", hdr27, uint64(1)<<27)
	}
	// Must decode via BOTH StreamReader AND DataDog/zstd.NewReader!
	sr27, err := NewStreamReader(bytes.NewReader(buf27.Bytes()))
	if err != nil {
		t.Fatalf("NewStreamReader(long=27): %v", err)
	}
	got27SR, err := io.ReadAll(sr27)
	_ = sr27.Close()
	if err != nil || !bytes.Equal(got27SR, payload) {
		t.Fatalf("StreamReader(long=27) mismatch: err=%v len=%d vs %d", err, len(got27SR), len(payload))
	}
	dd27 := NewReader(bytes.NewReader(buf27.Bytes()))
	got27DD, err := io.ReadAll(dd27)
	_ = dd27.Close()
	if err != nil || !bytes.Equal(got27DD, payload) {
		t.Fatalf("DataDog NewReader(long=27) mismatch: err=%v len=%d vs %d", err, len(got27DD), len(payload))
	}

	// 2. --long=27 MT streaming (NbWorkers=4, OverlapLog=9, JobSize=4MiB) via CompressBytesToWriter
	if SupportsMultithread() {
		cfg27MT := Config{
			Level:      TargetLevel,
			Strategy:   StrategyLazy,
			NbWorkers:  4,
			OverlapLog: 9,
			JobSize:    4 << 20,
			Checksum:   true,
			Long:       true,
			WindowLog:  27,
		}
		var buf27MT bytes.Buffer
		if _, err := CompressBytesToWriter(&buf27MT, payload, cfg27MT); err != nil {
			t.Fatalf("CompressBytesToWriter(long=27 MT): %v", err)
		}
		hdrMT, err := InspectFrameHeader(buf27MT.Bytes())
		if err != nil || !hdrMT.HasChecksum || !hdrMT.ContentSizeKnown || hdrMT.ContentSize != uint64(len(payload)) {
			t.Fatalf("long=27 MT header mismatch: %+v err=%v", hdrMT, err)
		}
		gotMT, err := Decompress(nil, buf27MT.Bytes())
		if err != nil || !bytes.Equal(gotMT, payload) {
			t.Fatalf("Decompress(long=27 MT) mismatch: err=%v", err)
		}
	}

	// 3. --long=28 (256 MiB window) via CompressStream -> header encodes 256 MiB window (> DataDog's 128 MiB default limit)
	smallPay := bytes.Repeat([]byte("solpack-long28-window-test-data!"), 4096)
	cfg28 := Config{
		Level:     TargetLevel,
		Strategy:  StrategyLazy,
		Checksum:  true,
		Long:      true,
		WindowLog: 28,
	}
	var buf28 bytes.Buffer
	if _, err := CompressStream(&buf28, bytes.NewReader(smallPay), cfg28); err != nil {
		t.Fatalf("CompressStream(long=28): %v", err)
	}
	hdr28, err := InspectFrameHeader(buf28.Bytes())
	if err != nil {
		t.Fatalf("InspectFrameHeader(long=28): %v", err)
	}
	if !hdr28.HasChecksum || hdr28.WindowSize != (1<<28) {
		t.Fatalf("long=28 header mismatch: %+v (want checksum=true, window=%d)", hdr28, uint64(1)<<28)
	}

	// Must decompress seamlessly via StreamReader, Decompress, and DecompressConcatParallel (windowLogMax=31)!
	sr28, err := NewStreamReader(bytes.NewReader(buf28.Bytes()))
	if err != nil {
		t.Fatalf("NewStreamReader(long=28): %v", err)
	}
	got28SR, err := io.ReadAll(sr28)
	_ = sr28.Close()
	if err != nil || !bytes.Equal(got28SR, smallPay) {
		t.Fatalf("StreamReader(long=28) mismatch: err=%v len=%d vs %d", err, len(got28SR), len(smallPay))
	}
	got28D, err := Decompress(nil, buf28.Bytes())
	if err != nil || !bytes.Equal(got28D, smallPay) {
		t.Fatalf("Decompress(long=28) mismatch: err=%v len=%d vs %d", err, len(got28D), len(smallPay))
	}
	got28Par, err := DecompressConcatParallel(nil, buf28.Bytes(), 4)
	if err != nil || !bytes.Equal(got28Par, smallPay) {
		t.Fatalf("DecompressConcatParallel(long=28) mismatch: err=%v len=%d vs %d", err, len(got28Par), len(smallPay))
	}

	// Verify that invalid windowLog is rejected cleanly.
	if _, err := InspectConfiguredParams(Config{Level: 15, Long: true, WindowLog: 9}); err == nil {
		t.Fatalf("expected error for windowLog=9 (< MinWindowLog)")
	}
	if _, err := InspectConfiguredParams(Config{Level: 15, Long: true, WindowLog: 32}); err == nil {
		t.Fatalf("expected error for windowLog=32 (> MaxWindowLog)")
	}
	// Verify nil writer/reader guards.
	if _, err := NewStreamWriter(nil, DefaultLazy15Config()); err == nil {
		t.Fatalf("expected error for nil writer")
	}
	if _, err := NewStreamReader(nil); err == nil {
		t.Fatalf("expected error for nil reader")
	}
	if _, err := InspectAllFrameHeaders(nil); !errors.Is(err, err) || err == nil {
		t.Fatalf("expected error for empty InspectAllFrameHeaders")
	}
}

type failAfterWriter struct {
	limit   int
	written int
	err     error
}

func (f *failAfterWriter) Write(p []byte) (int, error) {
	if f.written >= f.limit {
		return 0, f.err
	}
	remain := f.limit - f.written
	if len(p) <= remain {
		f.written += len(p)
		return len(p), nil
	}
	f.written += remain
	return remain, f.err
}

func TestFrameConfigAndWorkerBudget(t *testing.T) {
	base := DefaultLazy15Config()
	cases := []struct {
		n        int
		wantWLog int
		wantLong bool
	}{
		{0, MinWindowLog, false},
		{512, MinWindowLog, false},
		{1 << 10, 10, false},
		{64 << 10, 16, false},
		{1 << 20, 20, false},
		{2 << 20, 21, false},
		{4 << 20, 22, false},
		{8 << 20, 23, false},
		{(8 << 20) + 1, DefaultWindowLog, true},
		{16 << 20, DefaultWindowLog, true},
		{256 << 20, DefaultWindowLog, true},
	}
	for _, tc := range cases {
		got := frameConfig(base, tc.n)
		if got.WindowLog != tc.wantWLog || got.Long != tc.wantLong || !got.Checksum || got.Level != TargetLevel || got.Strategy != StrategyLazy {
			t.Errorf("frameConfig(base, %d) = %+v, want wlog=%d long=%v", tc.n, got, tc.wantWLog, tc.wantLong)
		}
	}

	// Verify explicit Long=false, WindowLog=0 stays unmodified.
	noLong := Config{Level: TargetLevel, Strategy: StrategyLazy, Checksum: true}
	if got := frameConfig(noLong, 4<<20); got.Long || got.WindowLog != 0 {
		t.Fatalf("frameConfig(noLong, 4MiB) = %+v, want Long=false WindowLog=0", got)
	}

	// Verify worker pool caps concurrency to stay within the C-heap budget on 14 x 8 MiB frames.
	bigChunks := make([][]byte, 14)
	dummy8M := make([]byte, 8<<20)
	for i := range bigChunks {
		bigChunks[i] = dummy8M
	}
	if w := framePoolWorkers(bigChunks, 32); w < 4 || w > 8 {
		t.Fatalf("framePoolWorkers(14x8MiB, 32) = %d, want in [4, 8]", w)
	}
	if w := framePoolWorkers(bigChunks[:3], 32); w != 3 {
		t.Fatalf("framePoolWorkers(3x8MiB, 32) = %d, want 3", w)
	}
	if w := framePoolWorkers(bigChunks, 1); w != 1 {
		t.Fatalf("framePoolWorkers(14x8MiB, 1) = %d, want 1", w)
	}

	// Verify per-frame config achieves <= size and <= CCtx RAM vs DefaultLazy15Config on SLPK-like data.
	pat := []byte(`{"slot":476574001,"fee":5000,"pubkey":"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA","amount":123456789},`)
	slpkLike := bytes.Repeat(pat, (2<<20)/len(pat))
	zOld, err := CompressWithConfig(nil, slpkLike, DefaultLazy15Config())
	if err != nil {
		t.Fatal(err)
	}
	var fc frameCompressor
	defer fc.close()
	zNew, err := fc.compress(DefaultLazy15Config(), slpkLike)
	if err != nil {
		t.Fatal(err)
	}
	if sz := cctxSizeof(fc.cctx); sz > 25<<20 {
		t.Fatalf("unexpectedly large CCtx for 2 MiB frame: %d bytes", sz)
	}
	if len(zNew) > len(zOld) {
		t.Fatalf("per-frame config regressed size: new=%d > old=%d", len(zNew), len(zOld))
	}
}

func TestCompressFramesToWriterParityAndErrors(t *testing.T) {
	comp := bytes.Repeat([]byte(`{"pubkey":"TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA","amount":123456},`), 8000)
	rnd := make([]byte, 256*1024+13)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	tail := bytes.Repeat([]byte("solpack-streaming-frame-tail!"), 4096)

	datasets := []struct {
		name   string
		chunks [][]byte
	}{
		{"empty_nil", nil},
		{"empty_slice", [][]byte{}},
		{"single_chunk", [][]byte{comp}},
		{"multi_large_tail", [][]byte{comp, comp[:65536], tail, rnd}},
		{"multi_with_empty_inner", [][]byte{comp, nil, rnd, tail, rnd[:180*1024]}},
		{"multi_tiny_tail_dd_compat", [][]byte{comp, rnd, comp[:65536], []byte("tiny-tail")}},
		{"all_tiny_frames", [][]byte{[]byte("aaa"), []byte("bbb"), []byte("ccc")}},
	}

	for _, ds := range datasets {
		t.Run(ds.name, func(t *testing.T) {
			var wantRaw []byte
			for _, c := range ds.chunks {
				wantRaw = append(wantRaw, c...)
			}
			ref, err := CompressFrames(ds.chunks, 1)
			if err != nil {
				t.Fatalf("CompressFrames(W=1): %v", err)
			}
			for _, w := range []int{1, 2, 6, 32} {
				gotSlice, err := CompressFrames(ds.chunks, w)
				if err != nil {
					t.Fatalf("CompressFrames(W=%d): %v", w, err)
				}
				if !bytes.Equal(gotSlice, ref) {
					t.Fatalf("CompressFrames(W=%d) != W=1: len %d vs %d", w, len(gotSlice), len(ref))
				}

				var buf bytes.Buffer
				n, err := CompressFramesToWriter(&buf, ds.chunks, Config{}, w)
				if err != nil {
					t.Fatalf("CompressFramesToWriter(W=%d): %v", w, err)
				}
				if n != int64(buf.Len()) {
					t.Fatalf("written count mismatch: returned %d vs buf %d", n, buf.Len())
				}
				if !bytes.Equal(buf.Bytes(), ref) {
					t.Fatalf("CompressFramesToWriter(W=%d) != CompressFrames: len %d vs %d", w, buf.Len(), len(ref))
				}
			}

			// Verify all 3 decompressors (including DataDog NewReader) decode identically.
			gotPar, err := DecompressConcatParallel(nil, ref, 8)
			if err != nil || !bytes.Equal(gotPar, wantRaw) {
				t.Fatalf("DecompressConcatParallel mismatch: err=%v len=%d vs %d", err, len(gotPar), len(wantRaw))
			}
			sr, err := NewStreamReader(bytes.NewReader(ref))
			if err != nil {
				t.Fatalf("NewStreamReader: %v", err)
			}
			gotSR, err := io.ReadAll(sr)
			_ = sr.Close()
			if err != nil || !bytes.Equal(gotSR, wantRaw) {
				t.Fatalf("StreamReader mismatch: err=%v len=%d vs %d", err, len(gotSR), len(wantRaw))
			}
			ddR := NewReader(bytes.NewReader(ref))
			gotDD, err := io.ReadAll(ddR)
			_ = ddR.Close()
			if err != nil || !bytes.Equal(gotDD, wantRaw) {
				t.Fatalf("DataDog NewReader mismatch: err=%v len=%d vs %d", err, len(gotDD), len(wantRaw))
			}

			// Verify every frame carries XXH64 checksum and content size.
			hdrs, err := InspectAllFrameHeaders(ref)
			if err != nil || len(hdrs) == 0 {
				t.Fatalf("InspectAllFrameHeaders: hdrs=%d err=%v", len(hdrs), err)
			}
			for i, h := range hdrs {
				if !h.HasChecksum || !h.ContentSizeKnown {
					t.Fatalf("frame %d missing checksum/FCS: %+v", i, h)
				}
			}
		})
	}

	// Custom config: Checksum=false, WindowLog=20 -> headers must reflect HasChecksum=false.
	var noCheckBuf bytes.Buffer
	cfgNoCheck := Config{Level: TargetLevel, Strategy: StrategyLazy, Checksum: false, Long: false, WindowLog: 20}
	if _, err := CompressFramesToWriter(&noCheckBuf, [][]byte{comp, rnd}, cfgNoCheck, 4); err != nil {
		t.Fatalf("CompressFramesToWriter(noCheck): %v", err)
	}
	hdrs, err := InspectAllFrameHeaders(noCheckBuf.Bytes())
	if err != nil || len(hdrs) != 2 {
		t.Fatalf("InspectAllFrameHeaders(noCheck): %+v err=%v", hdrs, err)
	}
	for i, h := range hdrs {
		if h.HasChecksum {
			t.Fatalf("frame %d unexpectedly has checksum enabled", i)
		}
	}

	// Error handling: nil writer and mid-stream failing writer (both W=1 and W=8 under -race).
	if _, err := CompressFramesToWriter(nil, [][]byte{comp}, Config{}, 4); err == nil {
		t.Fatalf("expected error for nil writer")
	}
	wantErr := errors.New("injected disk full")
	for _, w := range []int{1, 8} {
		fw := &failAfterWriter{limit: 1024, err: wantErr}
		if _, err := CompressFramesToWriter(fw, [][]byte{comp, rnd, tail, rnd}, Config{}, w); !errors.Is(err, wantErr) {
			t.Fatalf("CompressFramesToWriter(fail, W=%d): got %v, want %v", w, err, wantErr)
		}
	}
}
