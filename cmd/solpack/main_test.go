package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/cpuid/v2"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

// makeSyntheticSolanaJSON generates a valid multi-block Solana jsonParsed array
// whose bytes exercise standard structured encoding (and optional fallback tx).
func makeSyntheticSolanaJSON(seed byte, withFallback bool) []byte {
	sig1 := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0x11}, 64))
	sig2 := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0x22}, 64))
	bh0 := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0xA0}, 32))
	bh1 := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0xA1}, 32))
	bh2 := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0xA2}, 32))
	pkUser := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0x01}, 32))
	pkDest := solpack.EncodeBase58String(bytes.Repeat([]byte{seed + 0x04}, 32))
	rawData := solpack.EncodeBase58String([]byte{0x02, 0x40, 0x0d, 0x03, seed})

	baseHeight := 1000 + int(seed)*10
	baseSlot := 2000 + int(seed)*10

	block0 := fmt.Sprintf(
		`{"blockHeight":%d,"blockNumber":%d,"blockTime":1700000000,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[`+
			`{"meta":{"computeUnitsConsumed":1000,"costUnits":2000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1000000,1],"postTokenBalances":[],"preBalances":[1000000,1000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[`+
			`{"pubkey":"%s","signer":true,"source":"transaction","writable":true},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":true},`+
			`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`+
			`],"instructions":[`+
			`{"accounts":["%s","%s"],"data":"%s","programId":"%s","stackHeight":1}`+
			`],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`+
			`]}`,
		baseHeight, baseSlot, bh1, baseSlot-1, bh0,
		pkUser, pkDest, solpack.StrSystemProgram,
		pkUser, pkDest, rawData, solpack.StrSystemProgram,
		bh0, sig1,
	)

	var tx1 string
	if withFallback {
		// Non-null err & non-Ok status exercises raw fallback substream in SecFraming.
		tx1 = fmt.Sprintf(
			`{"meta":{"computeUnitsConsumed":500,"costUnits":1840,"err":{"InstructionError":[0,"Custom"]},"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":[],"status":{"Err":{"InstructionError":[0,"Custom"]}}},"transaction":{"message":{"accountKeys":[`+
				`{"pubkey":"%s","signer":true,"source":"transaction","writable":true},`+
				`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`+
				`],"instructions":[`+
				`{"parsed":{"info":{"destination":"%s","lamports":1234,"source":"%s"},"type":"transfer"},"program":"system","programId":"%s","stackHeight":1}`+
				`],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkUser, solpack.StrSystemProgram,
			pkUser, pkUser, solpack.StrSystemProgram,
			bh1, sig2,
		)
	} else {
		tx1 = fmt.Sprintf(
			`{"meta":{"computeUnitsConsumed":500,"costUnits":1840,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[`+
				`{"pubkey":"%s","signer":true,"source":"transaction","writable":true},`+
				`{"pubkey":"%s","signer":false,"source":"transaction","writable":false}`+
				`],"instructions":[`+
				`{"parsed":{"info":{"destination":"%s","lamports":1234,"source":"%s"},"type":"transfer"},"program":"system","programId":"%s","stackHeight":1}`+
				`],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkUser, solpack.StrSystemProgram,
			pkUser, pkUser, solpack.StrSystemProgram,
			bh1, sig2,
		)
	}

	block1 := fmt.Sprintf(
		`{"blockHeight":%d,"blockNumber":%d,"blockTime":1700000001,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[%s]}`,
		baseHeight+1, baseSlot+1, bh2, baseSlot, bh1, tx1,
	)

	return []byte("[" + block0 + "\n," + block1 + "\n]")
}

func readErrorLogRecords(t *testing.T, path string) []ErrorRecord {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open error log %s: %v", path, err)
	}
	defer f.Close()

	var recs []ErrorRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r ErrorRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal error log line %q: %v", line, err)
		}
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan error log: %v", err)
	}
	return recs
}

func readFailedFileList(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open failed file list %s: %v", path, err)
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			lines = append(lines, line)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan failed file list %s: %v", path, err)
	}
	return lines
}

func TestDefaultThreadsForCPU(t *testing.T) {
	cases := []struct {
		numCPU int
		want   int
	}{
		{64, 32},
		{32, 16},
		{24, 12},
		{16, 8},
		{8, 4},
		{4, 2},
		{2, 1},
		{1, 1},
		{0, 1},
	}
	for _, tc := range cases {
		if got := defaultThreadsForCPU(tc.numCPU); got != tc.want {
			t.Errorf("defaultThreadsForCPU(%d) = %d, want %d", tc.numCPU, got, tc.want)
		}
	}
}

func TestResolveThreadPlan(t *testing.T) {
	cases := []struct {
		name           string
		threads        int
		jobs           int
		numFiles       int
		numCPU         int
		wantThreads    int
		wantJobs       int
		wantPerWorkers int
	}{
		{"default single file (32 CPU)", 16, 0, 1, 32, 16, 1, 16},
		{"default 2 files (32 CPU)", 16, 0, 2, 32, 16, 2, 8},
		{"default 4 files (32 CPU)", 16, 0, 4, 32, 16, 4, 4},
		{"default 20 files (32 CPU)", 16, 0, 20, 32, 16, 4, 4},
		{"max 32 threads 20 files (32 CPU)", 32, 0, 20, 32, 32, 8, 4},
		{"over-max clamped to 32 on 32 CPU", 64, 0, 10, 32, 32, 8, 4},
		{"zero defaults to half of 32 CPU (16)", 0, 0, 8, 32, 16, 4, 4},
		{"zero defaults to half of 16 CPU (8)", 0, 0, 8, 16, 8, 2, 4},
		{"zero defaults to min 1 on 1 CPU", 0, 0, 8, 1, 1, 1, 1},
		{"64 CPU allows 64 batch threads", 64, 0, 20, 64, 64, 16, 4},
		{"64 CPU single file clamps per-file workers to 32", 64, 0, 1, 64, 64, 1, 32},
		{"small thread count 3", 3, 0, 10, 32, 3, 1, 3},
		{"explicit jobs=16", 16, 16, 20, 32, 16, 16, 1},
		{"explicit jobs capped by numFiles", 16, 8, 3, 32, 16, 3, 5},
		{"explicit jobs capped by MaxWorkers on 32 CPU", 32, 64, 100, 32, 32, 32, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotT, gotJ, gotW := resolveThreadPlanForCPU(tc.threads, tc.jobs, tc.numFiles, tc.numCPU)
			if gotT != tc.wantThreads || gotJ != tc.wantJobs || gotW != tc.wantPerWorkers {
				t.Fatalf("resolveThreadPlanForCPU(%d,%d,%d,%d) = (%d,%d,%d), want (%d,%d,%d)",
					tc.threads, tc.jobs, tc.numFiles, tc.numCPU,
					gotT, gotJ, gotW,
					tc.wantThreads, tc.wantJobs, tc.wantPerWorkers)
			}
		})
	}
}

func TestBatchCompressVerifyDecompressRoundtrip(t *testing.T) {
	tmp := t.TempDir()
	inDir := filepath.Join(tmp, "in")
	subDir := filepath.Join(inDir, "nested")
	outDir := filepath.Join(tmp, "out")
	decDir := filepath.Join(tmp, "dec")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	files := map[string][]byte{
		"a_range.json":                    makeSyntheticSolanaJSON(1, false),
		"b_range.json":                    makeSyntheticSolanaJSON(2, true), // exercises fallback visibility
		filepath.Join("nested", "c.json"): makeSyntheticSolanaJSON(3, false),
	}
	for rel, data := range files {
		if err := os.WriteFile(filepath.Join(inDir, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Non-matching file should be ignored by default *.json pattern.
	if err := os.WriteFile(filepath.Join(inDir, "readme.txt"), []byte("ignore me"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Direct default compress mode (defaults: -recursive=true, -skip-existing=true) discovers all 3 files including nested/c.json.
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"-in", inDir,
		"-out", outDir,
		"-threads", "8",
		"-jobs", "0",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compress failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "fallback=") {
		t.Errorf("expected fallback_bytes visibility in stdout:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "xxh3=OK(") {
		t.Errorf("expected xxh3=OK(<first12>) visibility in compress stdout:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "xxHash Verified:  3/3") {
		t.Errorf("expected xxHash Verified:  3/3 in compress summary:\n%s", stdout.String())
	}
	// Clean run must NOT create error log, failed-file list, or failed_cases directory.
	if _, err := os.Stat(filepath.Join(outDir, defaultErrorLogName)); !os.IsNotExist(err) {
		t.Errorf("expected no error log file on clean run, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, defaultFailedListName)); !os.IsNotExist(err) {
		t.Errorf("expected no failed file list on clean run, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, defaultFailedDirName)); !os.IsNotExist(err) {
		t.Errorf("expected no failed_cases dir on clean run, stat err=%v", err)
	}
	// Verify all expected .slpk.zst outputs exist and no .tmp leftovers exist.
	for rel := range files {
		zstRel := strings.TrimSuffix(rel, ".json") + slpkZstExt
		zstPath := filepath.Join(outDir, zstRel)
		if !existingNonEmptyFile(zstPath) {
			t.Fatalf("missing output %s", zstPath)
		}
		if _, err := os.Stat(zstPath + ".tmp"); !os.IsNotExist(err) {
			t.Fatalf("unexpected .tmp leftover %s.tmp", zstPath)
		}
	}

	// 2a. Re-run compress with defaults (-recursive=true, -skip-existing=true) -> all 3 files skipped cleanly.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"compress",
		"-in", inDir,
		"-out", outDir,
		"-threads", "8",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compress default skip-existing failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=3 ok=0 skipped=3") {
		t.Errorf("expected total=3 ok=0 skipped=3 by default, got:\n%s", stdout.String())
	}

	// 2b. Re-run compress with explicit -skip-existing=false -> overwrites/re-compresses all 3 files.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"compress",
		"-in", inDir,
		"-out", outDir,
		"-threads", "8",
		"-skip-existing=false",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compress -skip-existing=false failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=3 ok=3 skipped=0") {
		t.Errorf("expected total=3 ok=3 skipped=0 with -skip-existing=false, got:\n%s", stdout.String())
	}

	// 3a. Standalone verify subcommand with default -recursive=true verifies all 3 files.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"verify",
		"-in", outDir,
		"-orig", inDir,
		"-threads", "8",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("verify failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "ok=3 failed=0") {
		t.Errorf("expected ok=3 failed=0 in verify summary, got:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "xxh3=OK(") || !strings.Contains(stdout.String(), "xxHash Verified:  3/3") {
		t.Errorf("expected xxh3=OK(...) and xxHash Verified:  3/3 in verify output:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(outDir, defaultErrorLogName)); !os.IsNotExist(err) {
		t.Errorf("expected no error log after clean verify, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, defaultFailedListName)); !os.IsNotExist(err) {
		t.Errorf("expected no failed list after clean verify, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, defaultFailedDirName)); !os.IsNotExist(err) {
		t.Errorf("expected no failed_cases dir after clean verify, stat err=%v", err)
	}

	// 3b. Standalone verify with explicit -recursive=false only checks the 2 top-level files.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"verify",
		"-in", outDir,
		"-orig", inDir,
		"-threads", "4",
		"-recursive=false",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("verify -recursive=false failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=2 ok=2 failed=0") {
		t.Errorf("expected total=2 ok=2 failed=0 for verify -recursive=false, got:\n%s", stdout.String())
	}

	// 4a. Concurrent folder decompress with default -recursive=true and byte-exact comparison.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"decompress",
		"-in", outDir,
		"-out", decDir,
		"-threads", "8",
		"-jobs", "3",
		"-xxhash",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("decompress failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), " | xxh3=") {
		t.Errorf("expected xxh3 digest in decompress -xxhash output:\n%s", stdout.String())
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(decDir, rel))
		if err != nil {
			t.Fatalf("read decompressed %s: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("roundtrip byte mismatch for %s", rel)
		}
	}

	// 4b. Re-run decompress with default -skip-existing=true -> all 3 files skipped cleanly.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"decompress",
		"-in", outDir,
		"-out", decDir,
		"-threads", "4",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("decompress default skip-existing failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=3 ok=0 skipped=3") {
		t.Errorf("expected total=3 ok=0 skipped=3 for default decompress re-run, got:\n%s", stdout.String())
	}

	// 4c. Re-run decompress with explicit -skip-existing=false -> overwrites all 3 files.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"decompress",
		"-in", outDir,
		"-out", decDir,
		"-threads", "4",
		"-skip-existing=false",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("decompress -skip-existing=false failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=3 ok=3 skipped=0") {
		t.Errorf("expected total=3 ok=3 skipped=0 for decompress -skip-existing=false, got:\n%s", stdout.String())
	}

	// 4d. Non-recursive decompress (-recursive=false) only restores the 2 top-level files.
	decNonRec := filepath.Join(tmp, "dec_nonrec")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"decompress",
		"-in", outDir,
		"-out", decNonRec,
		"-threads", "4",
		"-recursive=false",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("decompress -recursive=false failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=2 ok=2 skipped=0") {
		t.Errorf("expected total=2 ok=2 skipped=0 for decompress -recursive=false, got:\n%s", stdout.String())
	}

	// 5. Explicit non-recursive compress (-recursive=false) should only pick top-level files (2 files, not nested/c.json).
	outNonRec := filepath.Join(tmp, "out_nonrec")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"-in", inDir,
		"-out", outNonRec,
		"-threads", "4",
		"-recursive=false",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("non-recursive compress failed: %s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=2 ok=2") {
		t.Errorf("expected total=2 ok=2 for non-recursive run, got:\n%s", stdout.String())
	}
}

func TestSingleFileCompressDecompressVerifyAndDeleteSource(t *testing.T) {
	tmp := t.TempDir()
	origPath := filepath.Join(tmp, "single_block.json")
	origData := makeSyntheticSolanaJSON(7, false)
	if err := os.WriteFile(origPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Compress single file with default -out (beside input).
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{"-in", origPath, "-threads", "4"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("single-file compress failed: %s\n%s", stdout.String(), stderr.String())
	}
	zstPath := filepath.Join(tmp, "single_block.slpk.zst")
	if !existingNonEmptyFile(zstPath) {
		t.Fatalf("expected %s to exist", zstPath)
	}

	// Verify single file without -orig (auto-detects sibling .json).
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"verify", "-in", zstPath, "-threads", "4"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("single-file verify failed: %s\n%s", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "byte-exact") {
		t.Errorf("expected auto-detected byte-exact verification, got:\n%s", stdout.String())
	}

	// Decompress using `decode` alias to explicit output path.
	decPath := filepath.Join(tmp, "restored.json")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"decode", "-in", zstPath, "-out", decPath, "-workers", "4", "-xxhash"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("single-file decode failed: %s\n%s", stdout.String(), stderr.String())
	}
	origHash, _, err := hashFile(origPath)
	if err != nil {
		t.Fatalf("hashFile(%s): %v", origPath, err)
	}
	if !strings.Contains(stdout.String(), " | xxh3="+origHash) {
		t.Errorf("expected exact xxh3=%s in decode -xxhash stdout:\n%s", origHash, stdout.String())
	}
	got, err := os.ReadFile(decPath)
	if err != nil || !bytes.Equal(got, origData) {
		t.Fatalf("single-file roundtrip mismatch: err=%v", err)
	}

	// Test -delete-source=true removes original ONLY after verified rename.
	delSrc := filepath.Join(tmp, "to_delete.json")
	delOut := filepath.Join(tmp, "to_delete.slpk.zst")
	if err := os.WriteFile(delSrc, origData, 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"-in", delSrc, "-out", delOut, "-delete-source=true", "-threads", "4"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compress -delete-source failed: %s\n%s", stdout.String(), stderr.String())
	}
	if _, err := os.Stat(delSrc); !os.IsNotExist(err) {
		t.Fatalf("expected source %s to be deleted after verified compress", delSrc)
	}
	if !existingNonEmptyFile(delOut) {
		t.Fatalf("expected output %s to exist", delOut)
	}

	// Integrity-only verify when original JSON is absent.
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"verify", "-in", delOut, "-threads", "4"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("integrity-only verify failed: %s\n%s", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "integrity-only") {
		t.Errorf("expected integrity-only mode when orig JSON is absent, got:\n%s", stdout.String())
	}
}

func TestErrorTrackingBadInputs(t *testing.T) {
	tmp := t.TempDir()
	inDir := filepath.Join(tmp, "in")
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1 valid file + 3 distinct malformed/empty files.
	if err := os.WriteFile(filepath.Join(inDir, "01_valid.json"), makeSyntheticSolanaJSON(9, false), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "02_empty.json"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "03_notjson.json"), []byte("502 Bad Gateway"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inDir, "04_truncated.json"), []byte(`[{"blockHeight":123`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"-in", inDir,
		"-out", outDir,
		"-threads", "8",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit code when batch has bad files\nstdout:\n%s", stdout.String())
	}

	// Valid file must still succeed.
	if !existingNonEmptyFile(filepath.Join(outDir, "01_valid.slpk.zst")) {
		t.Fatalf("expected 01_valid.slpk.zst to succeed despite other bad files")
	}
	// Bad files must not leave final outputs or .tmp files.
	for _, base := range []string{"02_empty", "03_notjson", "04_truncated"} {
		p := filepath.Join(outDir, base+slpkZstExt)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("bad file left unexpected output %s", p)
		}
		if _, err := os.Stat(p + ".tmp"); !os.IsNotExist(err) {
			t.Errorf("bad file left unexpected tmp %s.tmp", p)
		}
	}

	// Inspect JSONL error log.
	errLogPath := filepath.Join(outDir, defaultErrorLogName)
	recs := readErrorLogRecords(t, errLogPath)
	if len(recs) != 3 {
		t.Fatalf("expected 3 error log records, got %d: %+v", len(recs), recs)
	}
	stages := map[string]ErrorStage{}
	for _, r := range recs {
		if r.Timestamp == "" || r.Error == "" || r.Command != "compress" {
			t.Errorf("incomplete error record: %+v", r)
		}
		stages[filepath.Base(r.InputPath)] = r.Stage
	}
	if stages["02_empty.json"] != StageStat {
		t.Errorf("02_empty.json stage=%q, want %q", stages["02_empty.json"], StageStat)
	}
	if stages["03_notjson.json"] != StageEncode {
		t.Errorf("03_notjson.json stage=%q, want %q", stages["03_notjson.json"], StageEncode)
	}
	if stages["04_truncated.json"] != StageEncode {
		t.Errorf("04_truncated.json stage=%q, want %q", stages["04_truncated.json"], StageEncode)
	}

	// Companion failed-file list must exist with the 3 exact failed input paths.
	failedListPath := filepath.Join(outDir, defaultFailedListName)
	failedLines := readFailedFileList(t, failedListPath)
	if len(failedLines) != 3 {
		t.Fatalf("expected 3 lines in failed-file list, got %d: %v", len(failedLines), failedLines)
	}
	wantFailed := map[string]bool{
		filepath.Join(inDir, "02_empty.json"):     true,
		filepath.Join(inDir, "03_notjson.json"):   true,
		filepath.Join(inDir, "04_truncated.json"): true,
	}
	for _, p := range failedLines {
		if !wantFailed[p] {
			t.Errorf("unexpected path in failed-file list: %q", p)
		}
		delete(wantFailed, p)
	}
	if len(wantFailed) != 0 {
		t.Errorf("missing expected failed paths from list: %v", wantFailed)
	}

	// Corrupt/empty input JSON must NOT create failed_cases/ directory.
	if _, err := os.Stat(filepath.Join(outDir, defaultFailedDirName)); !os.IsNotExist(err) {
		t.Errorf("expected no failed_cases dir for corrupt input JSON errors, stat err=%v", err)
	}
	if !strings.Contains(stdout.String(), "Error Log (JSONL):") || !strings.Contains(stdout.String(), "Failed File List:") {
		t.Errorf("expected Error Log (JSONL) and Failed File List in summary:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "Failed Repro Dir:") {
		t.Errorf("did not expect Failed Repro Dir when no repro artifacts saved:\n%s", stdout.String())
	}
}

func TestVerifyCorruptedAndSemanticDiffDiagnostics(t *testing.T) {
	tmp := t.TempDir()
	origData := makeSyntheticSolanaJSON(5, false)
	origPath := filepath.Join(tmp, "orig.json")
	if err := os.WriteFile(origPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Case A: Corrupted .slpk.zst bytes detected by verify.
	corruptZst := filepath.Join(tmp, "corrupt.slpk.zst")
	if err := os.WriteFile(corruptZst, []byte("not-a-valid-zstd-frame-1234567890"), 0o644); err != nil {
		t.Fatal(err)
	}
	errLogA := filepath.Join(tmp, "err_corrupt.jsonl")
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"verify", "-in", corruptZst, "-orig", origPath, "-error-log", errLogA, "-threads", "4",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected verify to fail on corrupted .slpk.zst")
	}
	recsA := readErrorLogRecords(t, errLogA)
	if len(recsA) != 1 || recsA[0].Stage != StageZstdDecompress {
		t.Fatalf("expected 1 StageZstdDecompress record, got %+v", recsA)
	}

	// Case B: Semantically DIVERGENT valid .slpk.zst compared against orig.json.
	divergentData := bytes.Replace(origData, []byte(`"lamports":1234`), []byte(`"lamports":9999`), 1)
	if bytes.Equal(divergentData, origData) {
		t.Fatal("failed to construct divergent JSON")
	}
	divBin, err := solpack.Encode(divergentData, solpack.Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	divZstBytes, err := solpack.CompressSLPK(divBin, 2)
	if err != nil {
		t.Fatal(err)
	}
	divZst := filepath.Join(tmp, "divergent.slpk.zst")
	if err := os.WriteFile(divZst, divZstBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	errLogB := filepath.Join(tmp, "err_divergent.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"verify", "-in", divZst, "-orig", origPath, "-error-log", errLogB, "-threads", "4",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected verify to fail on divergent data")
	}
	recsB := readErrorLogRecords(t, errLogB)
	if len(recsB) != 1 {
		t.Fatalf("expected 1 error record, got %d", len(recsB))
	}
	rB := recsB[0]
	if rB.Stage != StageVerifyMismatch {
		t.Fatalf("expected StageVerifyMismatch, got %q", rB.Stage)
	}
	if rB.HashAlgo != verifyHashAlgo {
		t.Errorf("HashAlgo = %q, want %q", rB.HashAlgo, verifyHashAlgo)
	}
	if len(rB.OrigHash) != 32 || len(rB.DecodedHash) != 32 || rB.OrigHash == rB.DecodedHash {
		t.Errorf("expected distinct 32-hex orig/decoded XXH3-128 hashes: orig=%q dec=%q", rB.OrigHash, rB.DecodedHash)
	}
	if rB.Diff == nil {
		t.Fatalf("expected non-nil DiffDiagnostic on verify_mismatch")
	}
	wantOff := int64(bytes.Index(origData, []byte("1234")))
	if rB.Diff.FirstDiffOffset != wantOff {
		t.Errorf("FirstDiffOffset = %d, want %d", rB.Diff.FirstDiffOffset, wantOff)
	}
	if rB.Diff.BlockIndex != 1 || rB.Diff.LineNumber != 2 {
		t.Errorf("got block_index=%d line_number=%d, want block=1 line=2", rB.Diff.BlockIndex, rB.Diff.LineNumber)
	}
	if !strings.Contains(rB.Diff.ExpectedSnippet, "1234") || !strings.Contains(rB.Diff.ActualSnippet, "9999") {
		t.Errorf("snippets did not capture diff context:\nexpected=%q\nactual=%q", rB.Diff.ExpectedSnippet, rB.Diff.ActualSnippet)
	}
	if rB.Diff.JSONSemanticallyEqual == nil || *rB.Diff.JSONSemanticallyEqual {
		t.Errorf("expected json_semantically_equal=false for divergent data, got %v (note=%q)", rB.Diff.JSONSemanticallyEqual, rB.Diff.SemanticNote)
	}

	// Case C: Semantically EQUAL (reordered keys inside block 1, preserved losslessly by solpack)
	// triggers StageVerifyMismatch with json_semantically_equal=true.
	semEqData := bytes.Replace(origData,
		[]byte(`"blockHeight":1051,"blockNumber":2051`),
		[]byte(`"blockNumber":2051,"blockHeight":1051`), 1)
	if bytes.Equal(semEqData, origData) {
		t.Fatal("failed to construct key-reordered semantically equal JSON")
	}
	semBin, err := solpack.Encode(semEqData, solpack.Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	semZstBytes, err := solpack.CompressSLPK(semBin, 2)
	if err != nil {
		t.Fatal(err)
	}
	semZst := filepath.Join(tmp, "sem_equal.slpk.zst")
	if err := os.WriteFile(semZst, semZstBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	errLogC := filepath.Join(tmp, "err_semeq.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"verify", "-in", semZst, "-orig", origPath, "-error-log", errLogC, "-threads", "4",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected verify to fail on byte mismatch even when semantically equal")
	}
	recsC := readErrorLogRecords(t, errLogC)
	if len(recsC) != 1 || recsC[0].Diff == nil {
		t.Fatalf("expected 1 record with DiffDiagnostic, got %+v", recsC)
	}
	if recsC[0].Diff.BlockIndex != 1 {
		t.Errorf("expected diff in block 1, got block %d", recsC[0].Diff.BlockIndex)
	}
	if recsC[0].Diff.JSONSemanticallyEqual == nil || !*recsC[0].Diff.JSONSemanticallyEqual {
		t.Errorf("expected json_semantically_equal=true for key-reordered diff, got %v (note=%q)",
			recsC[0].Diff.JSONSemanticallyEqual, recsC[0].Diff.SemanticNote)
	}
}

func TestForcedPostCompressVerifyMismatchCleansTmp(t *testing.T) {
	tmp := t.TempDir()
	inPath := filepath.Join(tmp, "slot.json")
	outPath := filepath.Join(tmp, "slot.slpk.zst")
	errLogPath := filepath.Join(tmp, "errors.jsonl")

	origData := makeSyntheticSolanaJSON(11, false)
	if err := os.WriteFile(inPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Pre-build a valid .slpk.zst with different content to inject into .tmp right before verification.
	alteredData := bytes.Replace(origData, []byte(`"fee":5000`), []byte(`"fee":5001`), 1)
	altBin, err := solpack.Encode(alteredData, solpack.Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	altZst, err := solpack.CompressSLPK(altBin, 2)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	sum := runBatchCompress(context.Background(), compressConfig{
		InPath:       inPath,
		OutPath:      outPath,
		Threads:      4,
		Verify:       true,
		ErrorLogPath: errLogPath,
		Stdout:       &stdout,
		Stderr:       &stderr,
		testAfterWriteTmp: func(tmpPath string) error {
			return os.WriteFile(tmpPath, altZst, 0o644)
		},
	})

	if sum.Failed != 1 || sum.Succeeded != 0 {
		t.Fatalf("expected failed=1 succeeded=0, got %+v", sum)
	}
	// Atomic guarantee: neither final .slpk.zst nor .tmp may remain on disk.
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("unverified output %s must not exist", outPath)
	}
	if _, err := os.Stat(outPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file %s.tmp was not deleted on verification failure", outPath)
	}

	recs := readErrorLogRecords(t, errLogPath)
	if len(recs) != 1 || recs[0].Stage != StageVerifyMismatch || recs[0].Diff == nil {
		t.Fatalf("expected 1 verify_mismatch record with diff, got %+v", recs)
	}
	rec := recs[0]
	if rec.HashAlgo != verifyHashAlgo {
		t.Errorf("HashAlgo = %q, want %q", rec.HashAlgo, verifyHashAlgo)
	}
	if len(rec.OrigHash) != 32 || len(rec.DecodedHash) != 32 || rec.OrigHash == rec.DecodedHash {
		t.Errorf("expected distinct 32-hex orig/decoded XXH3-128 hashes: orig=%q dec=%q", rec.OrigHash, rec.DecodedHash)
	}
	if rec.Diff.BlockIndex != 0 {
		t.Errorf("expected mismatch in block 0, got block %d", rec.Diff.BlockIndex)
	}
	if rec.Diff.JSONSemanticallyEqual == nil || *rec.Diff.JSONSemanticallyEqual {
		t.Errorf("expected json_semantically_equal=false, got %v", rec.Diff.JSONSemanticallyEqual)
	}

	// Verify companion failed-file list contains the exact failed input path.
	failedListPath := filepath.Join(tmp, defaultFailedListName)
	failedLines := readFailedFileList(t, failedListPath)
	if len(failedLines) != 1 || failedLines[0] != inPath {
		t.Fatalf("failed-file list = %v, want [%q]", failedLines, inPath)
	}

	// Verify reproducer single-block expected/actual JSONs and preserved failed archive.
	failedDir := filepath.Join(tmp, defaultFailedDirName)
	if rec.Diff.ReproExpectedPath == "" || rec.Diff.ReproActualPath == "" {
		t.Fatalf("expected non-empty repro paths in DiffDiagnostic, got %+v", rec.Diff)
	}
	if filepath.Dir(rec.Diff.ReproExpectedPath) != failedDir || filepath.Dir(rec.Diff.ReproActualPath) != failedDir {
		t.Errorf("repro paths not inside %s: exp=%q act=%q", failedDir, rec.Diff.ReproExpectedPath, rec.Diff.ReproActualPath)
	}
	if !strings.HasSuffix(rec.Diff.ReproExpectedPath, ".block0.expected.json") || !strings.HasSuffix(rec.Diff.ReproActualPath, ".block0.actual.json") {
		t.Errorf("unexpected repro filenames: exp=%q act=%q", rec.Diff.ReproExpectedPath, rec.Diff.ReproActualPath)
	}
	expJSON, err := os.ReadFile(rec.Diff.ReproExpectedPath)
	if err != nil {
		t.Fatalf("read repro expected json: %v", err)
	}
	actJSON, err := os.ReadFile(rec.Diff.ReproActualPath)
	if err != nil {
		t.Fatalf("read repro actual json: %v", err)
	}
	if !json.Valid(expJSON) || !json.Valid(actJSON) {
		t.Fatalf("repro JSONs must be valid JSON: expValid=%v actValid=%v", json.Valid(expJSON), json.Valid(actJSON))
	}
	if !bytes.Contains(expJSON, []byte(`"fee":5000`)) || !bytes.Contains(actJSON, []byte(`"fee":5001`)) {
		t.Errorf("repro block JSONs did not capture expected vs actual block contents")
	}
	if rec.FailedArchivePath == "" {
		t.Fatalf("expected failed_archive_path to be recorded on verify_mismatch")
	}
	if filepath.Dir(rec.FailedArchivePath) != failedDir || !strings.HasSuffix(rec.FailedArchivePath, ".failed.slpk.zst") {
		t.Errorf("unexpected failed_archive_path: %q", rec.FailedArchivePath)
	}
	savedZst, err := os.ReadFile(rec.FailedArchivePath)
	if err != nil {
		t.Fatalf("read preserved failed archive: %v", err)
	}
	if !bytes.Equal(savedZst, altZst) {
		t.Errorf("preserved failed archive bytes do not match failing .slpk.zst")
	}
	// Summary must report all three tracking paths.
	outStr := stdout.String()
	for _, want := range []string{"xxHash Verified:  0/1", "Error Log (JSONL):", "Failed File List:", "Failed Repro Dir:"} {
		if !strings.Contains(outStr, want) {
			t.Errorf("missing %q in summary output:\n%s", want, outStr)
		}
	}
}

func TestPanicRecoveryIsolatesFailedFile(t *testing.T) {
	tmp := t.TempDir()
	inDir := filepath.Join(tmp, "in")
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := byte(1); i <= 4; i++ {
		name := fmt.Sprintf("block_%d.json", i)
		if err := os.WriteFile(filepath.Join(inDir, name), makeSyntheticSolanaJSON(i, false), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var stdout, stderr bytes.Buffer
	sum := runBatchCompress(context.Background(), compressConfig{
		InPath:  inDir,
		OutPath: outDir,
		Threads: 8,
		Jobs:    4,
		Verify:  true,
		Stdout:  &stdout,
		Stderr:  &stderr,
		testBeforeEncode: func(inPath string) {
			if filepath.Base(inPath) == "block_2.json" {
				panic("simulated worker panic on block_2")
			}
		},
	})

	if sum.Succeeded != 3 || sum.Failed != 1 {
		t.Fatalf("expected 3 succeeded and 1 failed, got %+v", sum)
	}
	if _, err := os.Stat(filepath.Join(outDir, "block_2.slpk.zst")); !os.IsNotExist(err) {
		t.Fatalf("panicking file must not leave final output")
	}
	recs := readErrorLogRecords(t, filepath.Join(outDir, defaultErrorLogName))
	if len(recs) != 1 || recs[0].Stage != StagePanic || recs[0].StackTrace == "" {
		t.Fatalf("expected 1 panic record with stack trace, got %+v", recs)
	}
}

func TestContextCancellationStopsBatchCleanly(t *testing.T) {
	tmp := t.TempDir()
	inDir := filepath.Join(tmp, "in")
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := byte(1); i <= 4; i++ {
		name := fmt.Sprintf("c_%d.json", i)
		if err := os.WriteFile(filepath.Join(inDir, name), makeSyntheticSolanaJSON(i, false), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled context

	var stdout, stderr bytes.Buffer
	sum := runBatchCompress(ctx, compressConfig{
		InPath:  inDir,
		OutPath: outDir,
		Threads: 4,
		Verify:  true,
		Stdout:  &stdout,
		Stderr:  &stderr,
	})
	if sum.Cancelled != 4 || sum.Succeeded != 0 || sum.ok() {
		t.Fatalf("expected all 4 files cancelled, got %+v", sum)
	}
}

func TestErrorLoggerConcurrentSafety(t *testing.T) {
	tmp := t.TempDir()
	logPath := filepath.Join(tmp, "concurrent.jsonl")
	el, err := NewErrorLogger(logPath)
	if err != nil {
		t.Fatal(err)
	}

	const goroutines = 16
	const perG = 20
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < perG; i++ {
				if err := el.Log(ErrorRecord{
					Command:   "compress",
					Stage:     StageEncode,
					InputPath: fmt.Sprintf("g%d_f%d.json", id, i),
					Error:     "synthetic concurrent error",
				}); err != nil {
					t.Errorf("Log failed: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
	if err := el.Close(); err != nil {
		t.Fatal(err)
	}
	if el.Count() != goroutines*perG {
		t.Fatalf("Count()=%d, want %d", el.Count(), goroutines*perG)
	}
	recs := readErrorLogRecords(t, logPath)
	if len(recs) != goroutines*perG {
		t.Fatalf("parsed %d records, want %d", len(recs), goroutines*perG)
	}
}

func TestStreamingDefaultsLong27CheckAndFlags(t *testing.T) {
	tmp := t.TempDir()
	inPath := filepath.Join(tmp, "sample.json")
	origData := makeSyntheticSolanaJSON(13, false)
	if err := os.WriteFile(inPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Default CLI invocation: auto half-CPU threads, -long=27 (128 MiB), -check=true, CanonMF streaming.
	outDefault := filepath.Join(tmp, "default.slpk.zst")
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{"-in", inPath, "-out", outDefault}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("default compress failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "long=27 (128 MiB)") || !strings.Contains(stdout.String(), "check=true") {
		t.Errorf("expected long=27 (128 MiB) and check=true in startup banner:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), fmt.Sprintf("auto=%d", defaultThreads())) {
		t.Errorf("expected auto=%d in startup banner:\n%s", defaultThreads(), stdout.String())
	}

	zBytes, err := os.ReadFile(outDefault)
	if err != nil {
		t.Fatal(err)
	}
	hdrs, err := zstdwrap.InspectAllFrameHeaders(zBytes)
	if err != nil {
		t.Fatalf("InspectAllFrameHeaders: %v", err)
	}
	if len(hdrs) < 1 {
		t.Fatalf("expected >= 1 RFC 8878 frames, got %d", len(hdrs))
	}
	for i, h := range hdrs {
		if !h.HasChecksum || !h.ContentSizeKnown {
			t.Fatalf("frame %d missing HasChecksum or ContentSizeKnown: %+v", i, h)
		}
	}

	// 2. Explicit -check=false produces checksumless frames; verify fails by default and passes with -check=false.
	outNoCheck := filepath.Join(tmp, "nocheck.slpk.zst")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"compress", "-in", inPath, "-out", outNoCheck, "-check=false", "-threads", "2"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compress -check=false failed: %s\n%s", stdout.String(), stderr.String())
	}
	ncBytes, err := os.ReadFile(outNoCheck)
	if err != nil {
		t.Fatal(err)
	}
	ncHdrs, err := zstdwrap.InspectAllFrameHeaders(ncBytes)
	if err != nil || len(ncHdrs) == 0 {
		t.Fatalf("InspectAllFrameHeaders(-check=false): hdrs=%+v err=%v", ncHdrs, err)
	}
	for i, h := range ncHdrs {
		if h.HasChecksum {
			t.Fatalf("expected HasChecksum=false on frame %d when -check=false, got %+v", i, h)
		}
	}
	errLogNC := filepath.Join(tmp, "nocheck_err.jsonl")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"verify", "-in", outNoCheck, "-orig", inPath, "-error-log", errLogNC, "-threads", "2"}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected verify (default -check=true) to reject checksumless archive")
	}
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{"verify", "-in", outNoCheck, "-orig", inPath, "-check=false", "-threads", "2"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected verify -check=false to accept checksumless archive: %s\n%s", stdout.String(), stderr.String())
	}

	// 3. Explicit -long 0 (disabled) and -long 28 (256 MiB) both roundtrip cleanly.
	for _, longArg := range []string{"0", "28"} {
		outP := filepath.Join(tmp, "long_"+longArg+".slpk.zst")
		decP := filepath.Join(tmp, "long_"+longArg+".json")
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(context.Background(), []string{"compress", "-in", inPath, "-out", outP, "-long", longArg, "-threads", "2"}, &stdout, &stderr); code != 0 {
			t.Fatalf("compress -long %s failed: %s\n%s", longArg, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(context.Background(), []string{"decompress", "-in", outP, "-out", decP, "-threads", "2"}, &stdout, &stderr); code != 0 {
			t.Fatalf("decompress -long %s failed: %s\n%s", longArg, stdout.String(), stderr.String())
		}
		got, err := os.ReadFile(decP)
		if err != nil || !bytes.Equal(got, origData) {
			t.Fatalf("roundtrip mismatch for -long %s: err=%v", longArg, err)
		}
	}

	// 4. Invalid -long values are rejected cleanly.
	for _, badLong := range []string{"9", "32", "-1"} {
		stdout.Reset()
		stderr.Reset()
		if code := runCLI(context.Background(), []string{"-in", inPath, "-long", badLong}, &stdout, &stderr); code == 0 {
			t.Errorf("expected non-zero exit code for invalid -long %s", badLong)
		}
	}
}

func TestOneBitSilentCorruptionDetectedByVerifyAndDecompress(t *testing.T) {
	tmp := t.TempDir()
	inPath := filepath.Join(tmp, "orig.json")
	origData := makeSyntheticSolanaJSON(19, false)
	if err := os.WriteFile(inPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}
	goodZst := filepath.Join(tmp, "good.slpk.zst")

	var stdout, stderr bytes.Buffer
	if code := runCLI(context.Background(), []string{"-in", inPath, "-out", goodZst, "-threads", "4"}, &stdout, &stderr); code != 0 {
		t.Fatalf("compress failed: %s\n%s", stdout.String(), stderr.String())
	}
	goodBytes, err := os.ReadFile(goodZst)
	if err != nil {
		t.Fatal(err)
	}
	hdrs, err := zstdwrap.InspectAllFrameHeaders(goodBytes)
	if err != nil || len(hdrs) == 0 {
		t.Fatalf("InspectAllFrameHeaders on compressed output failed: hdrs=%+v err=%v", hdrs, err)
	}
	for i, h := range hdrs {
		if !h.HasChecksum {
			t.Fatalf("expected HasChecksum=true on frame %d, got %+v", i, h)
		}
	}

	corruptCases := []struct {
		name string
		flip func([]byte)
	}{
		{
			name: "checksum_1bit",
			flip: func(b []byte) { b[len(b)-1] ^= 0x01 },
		},
		{
			name: "payload_1bit",
			flip: func(b []byte) { b[len(b)/2] ^= 0x08 },
		},
	}

	for _, tc := range corruptCases {
		t.Run(tc.name, func(t *testing.T) {
			badData := append([]byte(nil), goodBytes...)
			tc.flip(badData)
			badPath := filepath.Join(tmp, tc.name+".slpk.zst")
			if err := os.WriteFile(badPath, badData, 0o644); err != nil {
				t.Fatal(err)
			}

			// Verify MUST fail and record structured JSONL error.
			verErrLog := filepath.Join(tmp, tc.name+"_verify_errors.jsonl")
			stdout.Reset()
			stderr.Reset()
			code := runCLI(context.Background(), []string{
				"verify", "-in", badPath, "-orig", inPath, "-error-log", verErrLog, "-threads", "4",
			}, &stdout, &stderr)
			if code == 0 {
				t.Fatalf("verify unexpectedly succeeded on %s", tc.name)
			}
			verRecs := readErrorLogRecords(t, verErrLog)
			if len(verRecs) != 1 || verRecs[0].Stage != StageZstdDecompress {
				t.Fatalf("expected 1 StageZstdDecompress verify record for %s, got %+v", tc.name, verRecs)
			}

			// Decompress MUST fail, leave no output file, and record structured JSONL error.
			decOut := filepath.Join(tmp, tc.name+"_restored.json")
			decErrLog := filepath.Join(tmp, tc.name+"_decompress_errors.jsonl")
			stdout.Reset()
			stderr.Reset()
			code = runCLI(context.Background(), []string{
				"decompress", "-in", badPath, "-out", decOut, "-error-log", decErrLog, "-threads", "4",
			}, &stdout, &stderr)
			if code == 0 {
				t.Fatalf("decompress unexpectedly succeeded on %s", tc.name)
			}
			if _, err := os.Stat(decOut); !os.IsNotExist(err) {
				t.Fatalf("corrupted decompress left output file %s", decOut)
			}
			if _, err := os.Stat(decOut + ".tmp"); !os.IsNotExist(err) {
				t.Fatalf("corrupted decompress left tmp file %s.tmp", decOut)
			}
			decRecs := readErrorLogRecords(t, decErrLog)
			if len(decRecs) != 1 || decRecs[0].Stage != StageZstdDecompress {
				t.Fatalf("expected 1 StageZstdDecompress decompress record for %s, got %+v", tc.name, decRecs)
			}
		})
	}
}

func TestVerifyDisabledWarningAndTrackingFlags(t *testing.T) {
	tmp := t.TempDir()
	inPath := filepath.Join(tmp, "sample.json")
	origData := makeSyntheticSolanaJSON(23, false)
	if err := os.WriteFile(inPath, origData, 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. -verify=false must emit prominent warning on stderr and show 0/1 verified.
	outNoVer := filepath.Join(tmp, "nover.slpk.zst")
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"-in", inPath, "-out", outNoVer, "-verify=false", "-threads", "2",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compress -verify=false failed: %s\n%s", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "[WARNING] -verify=false: post-compression xxHash (XXH3-128) verification disabled") {
		t.Errorf("expected prominent -verify=false warning on stderr, got:\n%s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "xxHash Verified:  0/1") {
		t.Errorf("expected xxHash Verified:  0/1 in summary, got:\n%s", stdout.String())
	}

	// 2. -failed-dir "" disables reproducer creation on verify_mismatch and still writes -failed-list.
	altered := bytes.Replace(origData, []byte(`"fee":5000`), []byte(`"fee":7777`), 1)
	altBin, err := solpack.Encode(altered, solpack.Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	altZst, err := solpack.CompressSLPK(altBin, 2)
	if err != nil {
		t.Fatal(err)
	}
	altZstPath := filepath.Join(tmp, "alt.slpk.zst")
	if err := os.WriteFile(altZstPath, altZst, 0o644); err != nil {
		t.Fatal(err)
	}

	errLogDisabled := filepath.Join(tmp, "dis", "err.jsonl")
	failedListCustom := filepath.Join(tmp, "dis", "custom_failed.txt")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"verify",
		"-in", altZstPath,
		"-orig", inPath,
		"-error-log", errLogDisabled,
		"-failed-list", failedListCustom,
		"-failed-dir", "",
		"-threads", "2",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected verify mismatch to return non-zero")
	}
	if _, err := os.Stat(filepath.Join(tmp, "dis", defaultFailedDirName)); !os.IsNotExist(err) {
		t.Errorf("expected no failed_cases dir when -failed-dir \"\" is passed, stat err=%v", err)
	}
	recs := readErrorLogRecords(t, errLogDisabled)
	if len(recs) != 1 || recs[0].Diff == nil {
		t.Fatalf("expected 1 verify_mismatch record, got %+v", recs)
	}
	if recs[0].Diff.ReproExpectedPath != "" || recs[0].Diff.ReproActualPath != "" {
		t.Errorf("expected empty repro paths when -failed-dir \"\" is set, got %+v", recs[0].Diff)
	}
	flines := readFailedFileList(t, failedListCustom)
	if len(flines) != 1 || flines[0] != altZstPath {
		t.Errorf("custom failed-list = %v, want [%q]", flines, altZstPath)
	}

	// 3. Decompress failure writes to custom -failed-list.
	badZst := filepath.Join(tmp, "corrupt_dec.slpk.zst")
	if err := os.WriteFile(badZst, []byte("corrupt-zstd-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	decErrLog := filepath.Join(tmp, "dec_err", "err.jsonl")
	decFailedList := filepath.Join(tmp, "dec_err", "dec_failed.txt")
	stdout.Reset()
	stderr.Reset()
	code = runCLI(context.Background(), []string{
		"decompress",
		"-in", badZst,
		"-out", filepath.Join(tmp, "dec_out.json"),
		"-error-log", decErrLog,
		"-failed-list", decFailedList,
		"-threads", "2",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected decompress to fail on corrupt input")
	}
	decLines := readFailedFileList(t, decFailedList)
	if len(decLines) != 1 || decLines[0] != badZst {
		t.Errorf("decompress failed-list = %v, want [%q]", decLines, badZst)
	}
}

func TestConcurrentMultiFileFailuresRaceAndDeduplication(t *testing.T) {
	tmp := t.TempDir()

	// Part A: ErrorLogger concurrent deduplication under -race.
	logPath := filepath.Join(tmp, "race_err.jsonl")
	listPath := filepath.Join(tmp, "race_failed.txt")
	el, err := NewErrorLoggerWithFailedList(logPath, listPath)
	if err != nil {
		t.Fatal(err)
	}
	const uniqueFiles = 12
	const repeatsPerFile = 8
	var wg sync.WaitGroup
	for g := 0; g < repeatsPerFile; g++ {
		wg.Add(1)
		go func(round int) {
			defer wg.Done()
			for i := 0; i < uniqueFiles; i++ {
				if err := el.Log(ErrorRecord{
					Command:   "compress",
					Stage:     StageVerifyMismatch,
					InputPath: fmt.Sprintf("/data/block_%02d.json", i),
					Error:     fmt.Sprintf("dup round %d", round),
				}); err != nil {
					t.Errorf("Log failed: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
	if err := el.Close(); err != nil {
		t.Fatal(err)
	}
	if el.Count() != uniqueFiles*repeatsPerFile {
		t.Fatalf("JSONL count = %d, want %d", el.Count(), uniqueFiles*repeatsPerFile)
	}
	if el.FailedFileCount() != uniqueFiles {
		t.Fatalf("FailedFileCount = %d, want %d", el.FailedFileCount(), uniqueFiles)
	}
	dedupLines := readFailedFileList(t, listPath)
	if len(dedupLines) != uniqueFiles {
		t.Fatalf("deduplicated failed-list lines = %d, want %d: %v", len(dedupLines), uniqueFiles, dedupLines)
	}
	seen := make(map[string]bool, len(dedupLines))
	for _, l := range dedupLines {
		if seen[l] {
			t.Errorf("duplicate path in failed-file list: %q", l)
		}
		seen[l] = true
	}

	// Part B: Concurrent batch verify_mismatch with colliding basenames across subdirectories under -race.
	inDir := filepath.Join(tmp, "batch_in")
	outDir := filepath.Join(tmp, "batch_out")
	relPaths := []string{
		"slot.json",
		filepath.Join("subA", "slot.json"),
		filepath.Join("subB", "slot.json"),
		filepath.Join("subC", "slot.json"),
	}
	altByOut := make(map[string][]byte, len(relPaths))
	for idx, rel := range relPaths {
		orig := makeSyntheticSolanaJSON(byte(30+idx), false)
		inFile := filepath.Join(inDir, rel)
		if err := os.MkdirAll(filepath.Dir(inFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inFile, orig, 0o644); err != nil {
			t.Fatal(err)
		}
		altered := bytes.Replace(orig, []byte(`"lamports":1234`), []byte(fmt.Sprintf(`"lamports":%d`, 8000+idx)), 1)
		altBin, err := solpack.Encode(altered, solpack.Options{Workers: 1})
		if err != nil {
			t.Fatal(err)
		}
		altZst, err := solpack.CompressSLPK(altBin, 1)
		if err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(outDir, strings.TrimSuffix(rel, ".json")+slpkZstExt)
		altByOut[outFile+".tmp"] = altZst
	}

	var stdout, stderr bytes.Buffer
	sum := runBatchCompress(context.Background(), compressConfig{
		InPath:    inDir,
		OutPath:   outDir,
		Threads:   8,
		Jobs:      4,
		Verify:    true,
		Recursive: true,
		Stdout:    &stdout,
		Stderr:    &stderr,
		testAfterWriteTmp: func(tmpPath string) error {
			altZst, ok := altByOut[tmpPath]
			if !ok {
				return fmt.Errorf("unexpected tmpPath %s", tmpPath)
			}
			return os.WriteFile(tmpPath, altZst, 0o644)
		},
	})

	if sum.Failed != len(relPaths) || sum.Succeeded != 0 {
		t.Fatalf("expected failed=%d succeeded=0, got %+v", len(relPaths), sum)
	}
	if sum.FailedFileCount != int64(len(relPaths)) {
		t.Errorf("summary.FailedFileCount = %d, want %d", sum.FailedFileCount, len(relPaths))
	}
	// Each file produces 3 artifacts: expected.json, actual.json, failed.slpk.zst.
	if sum.ReproArtifacts != len(relPaths)*3 {
		t.Errorf("summary.ReproArtifacts = %d, want %d", sum.ReproArtifacts, len(relPaths)*3)
	}

	// Ensure NO final .slpk.zst or .tmp left in outDir.
	for _, rel := range relPaths {
		outFile := filepath.Join(outDir, strings.TrimSuffix(rel, ".json")+slpkZstExt)
		if _, err := os.Stat(outFile); !os.IsNotExist(err) {
			t.Errorf("unverified final output left behind: %s", outFile)
		}
		if _, err := os.Stat(outFile + ".tmp"); !os.IsNotExist(err) {
			t.Errorf("temp file left behind: %s.tmp", outFile)
		}
	}

	// Verify unique reproducer files and exact deduplicated failed_files.txt.
	recs := readErrorLogRecords(t, filepath.Join(outDir, defaultErrorLogName))
	if len(recs) != len(relPaths) {
		t.Fatalf("got %d error records, want %d", len(recs), len(relPaths))
	}
	expPaths := map[string]bool{}
	actPaths := map[string]bool{}
	arcPaths := map[string]bool{}
	for _, r := range recs {
		if r.Stage != StageVerifyMismatch || r.Diff == nil {
			t.Fatalf("unexpected record: %+v", r)
		}
		if r.Diff.ReproExpectedPath == "" || r.Diff.ReproActualPath == "" || r.FailedArchivePath == "" {
			t.Fatalf("missing repro paths on record %+v", r)
		}
		if expPaths[r.Diff.ReproExpectedPath] || actPaths[r.Diff.ReproActualPath] || arcPaths[r.FailedArchivePath] {
			t.Errorf("collision detected across concurrent reproducer paths: %+v", r)
		}
		expPaths[r.Diff.ReproExpectedPath] = true
		actPaths[r.Diff.ReproActualPath] = true
		arcPaths[r.FailedArchivePath] = true

		expB, err := os.ReadFile(r.Diff.ReproExpectedPath)
		if err != nil || !json.Valid(expB) {
			t.Errorf("invalid expected repro %s: err=%v", r.Diff.ReproExpectedPath, err)
		}
		actB, err := os.ReadFile(r.Diff.ReproActualPath)
		if err != nil || !json.Valid(actB) {
			t.Errorf("invalid actual repro %s: err=%v", r.Diff.ReproActualPath, err)
		}
		if !existingNonEmptyFile(r.FailedArchivePath) {
			t.Errorf("missing preserved archive %s", r.FailedArchivePath)
		}
	}

	batchFailedLines := readFailedFileList(t, filepath.Join(outDir, defaultFailedListName))
	if len(batchFailedLines) != len(relPaths) {
		t.Fatalf("batch failed-file list has %d lines, want %d: %v", len(batchFailedLines), len(relPaths), batchFailedLines)
	}
}

func TestVerifyFramingMismatchSavesValidJSONRepro(t *testing.T) {
	tmp := t.TempDir()
	fullTwoBlocks := makeSyntheticSolanaJSON(41, false)
	// Truncate to just block 0 as a valid 1-block JSON array: [block0\n]
	splitIdx := bytes.Index(fullTwoBlocks, []byte("\n,{"))
	if splitIdx < 0 {
		t.Fatal("could not locate block separator in synthetic JSON")
	}
	oneBlock := append(append([]byte(nil), fullTwoBlocks[:splitIdx]...), []byte("\n]")...)
	if !json.Valid(oneBlock) || !json.Valid(fullTwoBlocks) {
		t.Fatal("synthetic test inputs must be valid JSON")
	}

	origPath := filepath.Join(tmp, "two_blocks.json")
	if err := os.WriteFile(origPath, fullTwoBlocks, 0o644); err != nil {
		t.Fatal(err)
	}
	oneBin, err := solpack.Encode(oneBlock, solpack.Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	oneZst, err := solpack.CompressSLPK(oneBin, 2)
	if err != nil {
		t.Fatal(err)
	}
	zstPath := filepath.Join(tmp, "one_block.slpk.zst")
	if err := os.WriteFile(zstPath, oneZst, 0o644); err != nil {
		t.Fatal(err)
	}

	errLog := filepath.Join(tmp, "framing_err.jsonl")
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"verify", "-in", zstPath, "-orig", origPath, "-error-log", errLog, "-threads", "2",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected verify to fail on 1-block vs 2-block mismatch")
	}
	recs := readErrorLogRecords(t, errLog)
	if len(recs) != 1 || recs[0].Stage != StageVerifyMismatch || recs[0].Diff == nil {
		t.Fatalf("expected 1 verify_mismatch record with diff, got %+v", recs)
	}
	d := recs[0].Diff
	if d.ReproExpectedPath == "" || d.ReproActualPath == "" {
		t.Fatalf("expected reproducer paths for framing mismatch, got %+v", d)
	}
	expB, err := os.ReadFile(d.ReproExpectedPath)
	if err != nil || !json.Valid(expB) {
		t.Fatalf("expected valid JSON at %s: err=%v", d.ReproExpectedPath, err)
	}
	actB, err := os.ReadFile(d.ReproActualPath)
	if err != nil || !json.Valid(actB) {
		t.Fatalf("expected valid JSON at %s: err=%v", d.ReproActualPath, err)
	}
}

func TestChineseHelpOutput(t *testing.T) {
	numCPU := runtime.NumCPU()
	autoT := defaultThreadsForCPU(numCPU)

	topCases := []struct {
		name     string
		args     []string
		wantCode int
		useErr   bool
	}{
		{"-h", []string{"-h"}, 0, false},
		{"--help", []string{"--help"}, 0, false},
		{"help", []string{"help"}, 0, false},
		{"no-args", nil, 1, true},
	}

	topWant := []string{
		"字节级无损",
		fmt.Sprintf("检测到 CPU: %d 个逻辑核心 -> 自动默认 -threads=%d", numCPU, autoT),
		"用法:",
		"子命令:",
		"常用选项:",
		"-recursive=true",
		"-skip-existing=true",
		"-long 27",
		"-check=true",
		"-verify=true",
		"-xxhash=false",
		"xxHash (XXH3-128)",
	}

	for _, tc := range topCases {
		t.Run("top/"+tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(context.Background(), tc.args, &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("runCLI(%v) code = %d, want %d", tc.args, code, tc.wantCode)
			}
			out := stdout.String()
			if tc.useErr {
				out = stderr.String()
			}
			for _, w := range topWant {
				if !strings.Contains(out, w) {
					t.Errorf("help output missing %q:\n%s", w, out)
				}
			}
			if strings.Contains(out, "Usage of ") {
				t.Errorf("unexpected English flag usage header in output:\n%s", out)
			}
		})
	}

	subCases := []struct {
		name   string
		args   []string
		useOut bool
		want   []string
	}{
		{
			name: "compress -h",
			args: []string{"compress", "-h"},
			want: []string{
				"用法: solpack compress",
				"选项:",
				fmt.Sprintf("自动默认 -threads=%d", autoT),
				"-recursive",
				"（默认 true）",
				"-skip-existing",
				"-long",
				"（默认 27）",
				"-check",
				"-verify",
			},
		},
		{
			name: "encode -h",
			args: []string{"encode", "-h"},
			want: []string{
				"用法: solpack compress",
				"选项:",
				"-recursive",
				"-skip-existing",
			},
		},
		{
			name: "decompress -h",
			args: []string{"decompress", "-h"},
			want: []string{
				"用法: solpack decompress",
				"选项:",
				fmt.Sprintf("自动默认 -threads=%d", autoT),
				"-recursive",
				"-skip-existing",
				"-xxhash",
				"（默认 true）",
			},
		},
		{
			name: "decode -h",
			args: []string{"decode", "-h"},
			want: []string{
				"用法: solpack decompress",
				"-skip-existing",
			},
		},
		{
			name: "verify -h",
			args: []string{"verify", "-h"},
			want: []string{
				"用法: solpack verify",
				"选项:",
				fmt.Sprintf("自动默认 -threads=%d", autoT),
				"-recursive",
				"-check",
				"（默认 true）",
			},
		},
		{
			name: "bench -h",
			args: []string{"bench", "-h"},
			want: []string{
				"用法: solpack bench",
				"选项:",
				"-long",
				"（默认 27）",
				"-check",
				"（默认 true）",
			},
		},
		{
			name: "version -h",
			args: []string{"version", "-h"},
			want: []string{
				"用法: solpack version",
				"说明:",
			},
		},
		{
			name:   "help compress",
			args:   []string{"help", "compress"},
			useOut: true,
			want: []string{
				"用法: solpack compress",
				"选项:",
				"-recursive",
				"-skip-existing",
			},
		},
	}

	for _, tc := range subCases {
		t.Run("sub/"+tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI(context.Background(), tc.args, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("runCLI(%v) code = %d, want 0", tc.args, code)
			}
			out := stderr.String()
			if tc.useOut {
				out = stdout.String()
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("%s help missing %q:\n%s", tc.name, w, out)
				}
			}
			if strings.Contains(out, "Usage of ") || strings.Contains(out, "(default ") {
				t.Errorf("%s help leaked English flag output:\n%s", tc.name, out)
			}
		})
	}
}

func TestHashFileMultiBufferAndMismatchDetection(t *testing.T) {
	tmp := t.TempDir()
	// Exercise > 4 MiB streaming buffer boundary (5.25 MiB).
	const sz = (5 << 20) + (256 << 10) + 17
	data := make([]byte, sz)
	for i := range data {
		data[i] = byte((i*31 + 17) & 0xff)
	}
	p1 := filepath.Join(tmp, "a.bin")
	if err := os.WriteFile(p1, data, 0o644); err != nil {
		t.Fatal(err)
	}

	h1, n1, err := hashFile(p1)
	if err != nil {
		t.Fatalf("hashFile(p1): %v", err)
	}
	if n1 != sz {
		t.Fatalf("hashFile bytes = %d, want %d", n1, sz)
	}
	if len(h1) != 32 {
		t.Fatalf("expected 32-char XXH3-128 hex digest, got %q (len %d)", h1, len(h1))
	}

	// Streamed hashFile must match one-shot hashBytesXXH3 identically.
	wantBytes := hashBytesXXH3(data)
	wantHex := fmt.Sprintf("%x", wantBytes)
	if h1 != wantHex {
		t.Fatalf("hashFile=%s != one-shot=%s", h1, wantHex)
	}

	// Flipping 1 bit past the 4 MiB boundary must produce a different digest.
	data[4<<20+123] ^= 0x01
	p2 := filepath.Join(tmp, "b.bin")
	if err := os.WriteFile(p2, data, 0o644); err != nil {
		t.Fatal(err)
	}
	h2, n2, err := hashFile(p2)
	if err != nil {
		t.Fatalf("hashFile(p2): %v", err)
	}
	if n2 != sz || h2 == h1 {
		t.Fatalf("expected distinct digest after 1-bit flip: n2=%d h1=%s h2=%s", n2, h1, h2)
	}
}

func TestXXHashSIMDModeAndVersionBanner(t *testing.T) {
	// 1. Verify exact zeebo/xxh3 dispatch precedence across all SIMD tiers.
	cases := []struct {
		name     string
		features map[cpuid.FeatureID]bool
		want     string
	}{
		{
			name:     "AVX512F+AVX2+SSE2",
			features: map[cpuid.FeatureID]bool{cpuid.AVX512F: true, cpuid.AVX2: true, cpuid.SSE2: true},
			want:     "AVX-512+AVX2",
		},
		{
			name:     "AVX2+SSE2",
			features: map[cpuid.FeatureID]bool{cpuid.AVX2: true, cpuid.SSE2: true},
			want:     "AVX2",
		},
		{
			name:     "SSE2",
			features: map[cpuid.FeatureID]bool{cpuid.SSE2: true},
			want:     "SSE2",
		},
		{
			name:     "NEON/ASIMD",
			features: map[cpuid.FeatureID]bool{cpuid.ASIMD: true},
			want:     "NEON",
		},
		{
			name:     "scalar",
			features: map[cpuid.FeatureID]bool{},
			want:     "scalar",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := xxhashSIMDModeFor(func(f cpuid.FeatureID) bool { return tc.features[f] })
			if got != tc.want {
				t.Fatalf("xxhashSIMDModeFor(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}

	// 2. Live host xxhashSIMDMode() must be one of the known modes.
	mode := xxhashSIMDMode()
	valid := map[string]bool{
		"AVX-512+AVX2": true,
		"AVX2":         true,
		"SSE2":         true,
		"NEON":         true,
		"scalar":       true,
	}
	if !valid[mode] {
		t.Fatalf("unexpected xxhashSIMDMode() = %q", mode)
	}
	wantLabel := "xxHash: " + verifyHashAlgo + " (" + mode + ")"
	if gotLabel := "xxHash: " + xxhashLabel(); gotLabel != wantLabel {
		t.Fatalf("xxhashLabel() mismatch: got %q, want %q", gotLabel, wantLabel)
	}

	// 3. Verify `solpack version` displays the active xxHash SIMD mode cleanly.
	var stdout, stderr bytes.Buffer
	if code := runCLI(context.Background(), []string{"version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("solpack version failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), wantLabel) {
		t.Errorf("solpack version output missing %q:\n%s", wantLabel, stdout.String())
	}

	// 4. Verify compress, verify, decompress, and bench startup banners include the xxHash SIMD mode.
	tmp := t.TempDir()
	inPath := filepath.Join(tmp, "simd_check.json")
	zstPath := filepath.Join(tmp, "simd_check.slpk.zst")
	decPath := filepath.Join(tmp, "simd_check_dec.json")
	if err := os.WriteFile(inPath, makeSyntheticSolanaJSON(51, false), 0o644); err != nil {
		t.Fatal(err)
	}

	bannerCmds := []struct {
		name string
		args []string
	}{
		{"compress", []string{"compress", "-in", inPath, "-out", zstPath, "-threads", "2"}},
		{"verify", []string{"verify", "-in", zstPath, "-orig", inPath, "-threads", "2"}},
		{"decompress", []string{"decompress", "-in", zstPath, "-out", decPath, "-threads", "2"}},
		{"bench", []string{"bench", "-file", inPath, "-workers", "2", "-sections=false"}},
	}
	for _, bc := range bannerCmds {
		t.Run("banner/"+bc.name, func(t *testing.T) {
			stdout.Reset()
			stderr.Reset()
			if code := runCLI(context.Background(), bc.args, &stdout, &stderr); code != 0 {
				t.Fatalf("%s failed (code=%d)\nstdout:\n%s\nstderr:\n%s", bc.name, code, stdout.String(), stderr.String())
			}
			if !strings.Contains(stdout.String(), wantLabel) {
				t.Errorf("%s banner missing %q:\n%s", bc.name, wantLabel, stdout.String())
			}
		})
	}
}
