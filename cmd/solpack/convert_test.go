package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

func writeLegacyJSONZst(t *testing.T, path string, rawJSON []byte) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	zstBytes, err := zstdwrap.CompressLazy15(nil, rawJSON)
	if err != nil {
		t.Fatalf("compress legacy json.zst %s: %v", path, err)
	}
	if err := os.WriteFile(path, zstBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	return zstBytes
}

func TestBatchConvertOldZstToSolPackAndVerify(t *testing.T) {
	tmp := t.TempDir()
	oldDir := filepath.Join(tmp, "old_zst")
	outDir := filepath.Join(tmp, "solpack_out")
	refDir := filepath.Join(tmp, "ref_compress")
	decDir := filepath.Join(tmp, "restored")

	rawFiles := map[string][]byte{
		filepath.Join("434", "Solana_434000000-434000999.json.zst"): makeSyntheticSolanaJSON(11, false),
		filepath.Join("434", "Solana_434001000-434001999.json.zst"): makeSyntheticSolanaJSON(12, true),
		filepath.Join("476", "Solana_476000000-476000999.json.zst"): makeSyntheticSolanaJSON(13, false),
	}
	for rel, raw := range rawFiles {
		writeLegacyJSONZst(t, filepath.Join(oldDir, rel), raw)
	}
	// Non-matching file should be ignored by default *.json.zst pattern.
	if err := os.WriteFile(filepath.Join(oldDir, "notes.txt"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Convert directory with 32 threads and strict XXH3-128 verification.
	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"convert",
		"-in", oldDir,
		"-out", outDir,
		"-threads", "32",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("convert failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	outStr := stdout.String()
	if !strings.Contains(outStr, "xxHash Verified:  3/3") {
		t.Errorf("expected xxHash Verified:  3/3 in convert summary:\n%s", outStr)
	}
	if !strings.Contains(outStr, "xxh3=OK(") {
		t.Errorf("expected xxh3=OK(...) in convert output:\n%s", outStr)
	}
	if !strings.Contains(outStr, "Archive Size:") {
		t.Errorf("expected Archive Size summary in convert output:\n%s", outStr)
	}
	// Clean run must leave zero error tracking artifacts (fallback log IS expected because b_range has fallback).
	for _, artifact := range []string{defaultErrorLogName, defaultFailedListName, defaultFailedDirName} {
		if _, err := os.Stat(filepath.Join(outDir, artifact)); !os.IsNotExist(err) {
			t.Errorf("unexpected error artifact %s on clean convert run (err=%v)", artifact, err)
		}
	}
	fbLogPath := filepath.Join(outDir, defaultFallbackLogName)
	fbBytes, err := os.ReadFile(fbLogPath)
	if err != nil {
		t.Fatalf("expected fallback log %s for fallback file: %v", fbLogPath, err)
	}
	var fbRec FallbackRecord
	if err := json.Unmarshal(bytes.TrimSpace(fbBytes), &fbRec); err != nil {
		t.Fatalf("unmarshal fallback record: %v", err)
	}
	if fbRec.Command != "convert" || fbRec.FallbackBytes <= 0 || fbRec.FallbackItems <= 0 {
		t.Fatalf("unexpected fallback record: %+v", fbRec)
	}
	if !strings.HasSuffix(fbRec.InputPath, "Solana_434001000-434001999.json.zst") {
		t.Errorf("unexpected fallback record input path: %s", fbRec.InputPath)
	}

	// 2. Assert converted .slpk.zst is 100% bit-identical to compressing raw JSON directly
	// AND decompresses back to byte-identical raw JSON.
	for rel, origRaw := range rawFiles {
		slpkRel := strings.TrimSuffix(rel, jsonZstExt) + slpkZstExt
		convertedPath := filepath.Join(outDir, slpkRel)
		if !existingNonEmptyFile(convertedPath) {
			t.Fatalf("missing converted archive %s", convertedPath)
		}
		if _, err := os.Stat(convertedPath + ".tmp"); !os.IsNotExist(err) {
			t.Fatalf("unexpected leftover .tmp file %s.tmp", convertedPath)
		}

		// Compare bit-for-bit against direct raw JSON compression via EncodeFile.
		rawPath := filepath.Join(refDir, strings.TrimSuffix(rel, jsonZstExt)+".json")
		refOutPath := filepath.Join(refDir, slpkRel)
		if err := os.MkdirAll(filepath.Dir(rawPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(rawPath, origRaw, 0o644); err != nil {
			t.Fatal(err)
		}
		stdout.Reset()
		stderr.Reset()
		if c := runCLI(context.Background(), []string{"compress", "-in", rawPath, "-out", refOutPath, "-threads", "4"}, &stdout, &stderr); c != 0 {
			t.Fatalf("reference compress failed: %s", stderr.String())
		}
		convBytes, err := os.ReadFile(convertedPath)
		if err != nil {
			t.Fatal(err)
		}
		refBytes, err := os.ReadFile(refOutPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(convBytes, refBytes) {
			t.Fatalf("converted %s differs from direct compress of raw JSON (%d B vs %d B)", slpkRel, len(convBytes), len(refBytes))
		}
	}

	// 3. Decompress converted directory and compare every byte against original JSON.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI(context.Background(), []string{"decompress", "-in", outDir, "-out", decDir, "-threads", "8"}, &stdout, &stderr); code != 0 {
		t.Fatalf("decompress converted archives failed (code=%d): %s", code, stderr.String())
	}
	for rel, origRaw := range rawFiles {
		decPath := filepath.Join(decDir, strings.TrimSuffix(rel, jsonZstExt)+".json")
		gotRaw, err := os.ReadFile(decPath)
		if err != nil {
			t.Fatalf("read restored json %s: %v", decPath, err)
		}
		if !bytes.Equal(gotRaw, origRaw) {
			t.Fatalf("restored JSON %s differs from original (%d vs %d bytes)", rel, len(gotRaw), len(origRaw))
		}
	}

	// 4. Re-run convert with default -skip-existing=true (resume mode) -> all 3 skipped.
	stdout.Reset()
	stderr.Reset()
	if code := runCLI(context.Background(), []string{"repack", "-in", oldDir, "-out", outDir, "-threads", "8"}, &stdout, &stderr); code != 0 {
		t.Fatalf("repack resume failed (code=%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "total=3 ok=0 skipped=3") {
		t.Errorf("expected resume skip total=3 ok=0 skipped=3, got:\n%s", stdout.String())
	}

	// 5. Standalone verify -orig pointing directly at legacy .json.zst directory!
	stdout.Reset()
	stderr.Reset()
	if code := runCLI(context.Background(), []string{"verify", "-in", outDir, "-orig", oldDir, "-threads", "8"}, &stdout, &stderr); code != 0 {
		t.Fatalf("verify against legacy .json.zst dir failed (code=%d)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "ok=3 failed=0") || !strings.Contains(stdout.String(), "xxHash Verified:  3/3") {
		t.Errorf("unexpected verify output against legacy .json.zst dir:\n%s", stdout.String())
	}
}

func TestConvertXXHashMismatchLoggedWithReproAndCleansTmp(t *testing.T) {
	tmp := t.TempDir()
	inPath := filepath.Join(tmp, "434", "Solana_434000000-434000999.json.zst")
	outDir := filepath.Join(tmp, "out")
	outPath := filepath.Join(outDir, "434", "Solana_434000000-434000999.slpk.zst")

	origJSON := makeSyntheticSolanaJSON(21, false)
	writeLegacyJSONZst(t, inPath, origJSON)

	// Build a valid .slpk.zst from tampered JSON (changed lamports in block 1) so
	// Zstd + SLPK decoding succeed, isolating a pure XXH3-128 mismatch during verify.
	tamperedJSON := bytes.Replace(origJSON, []byte(`"lamports":1234`), []byte(`"lamports":9999`), 1)
	if bytes.Equal(tamperedJSON, origJSON) {
		t.Fatal("failed to construct tampered JSON")
	}
	tamperedBin, err := solpack.Encode(tamperedJSON, solpack.Options{Workers: 2})
	if err != nil {
		t.Fatal(err)
	}
	tamperedZst, err := solpack.CompressSLPK(tamperedBin, 2)
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	sum := runBatchConvert(context.Background(), convertConfig{
		InPath:   filepath.Join(tmp, "434"),
		OutPath:  filepath.Join(outDir, "434"),
		Threads:  4,
		Verify:   true,
		Stdout:   &stdout,
		Stderr:   &stderr,
		testAfterWriteTmp: func(tmpPath string) error {
			return os.WriteFile(tmpPath, tamperedZst, 0o644)
		},
	})

	if sum.ok() || sum.Failed != 1 || sum.Succeeded != 0 {
		t.Fatalf("expected 1 failure on xxHash mismatch, got summary=%+v\nstdout:\n%s", sum, stdout.String())
	}
	// Output must NOT be committed and .tmp must NOT remain.
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("expected no final output %s after xxHash mismatch", outPath)
	}
	if _, err := os.Stat(outPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("expected .tmp cleanup after xxHash mismatch")
	}

	// Verify JSONL error log recorded full xxHash mismatch + streaming diff diagnostic.
	recs := readErrorLogRecords(t, sum.ErrorLogPath)
	if len(recs) != 1 {
		t.Fatalf("expected 1 error record, got %d", len(recs))
	}
	rec := recs[0]
	if rec.Command != "convert" || rec.Stage != StageVerifyMismatch {
		t.Fatalf("unexpected record command/stage: %+v", rec)
	}
	if rec.HashAlgo != verifyHashAlgo || rec.OrigHash == "" || rec.DecodedHash == "" || rec.OrigHash == rec.DecodedHash {
		t.Fatalf("expected distinct xxh3-128 hashes recorded: %+v", rec)
	}
	if rec.SourceCompressedBytes <= 0 || rec.RawBytes != int64(len(origJSON)) {
		t.Fatalf("expected source compressed and raw byte counts recorded: %+v", rec)
	}
	if rec.Diff == nil {
		t.Fatalf("expected DiffDiagnostic on xxHash mismatch: %+v", rec)
	}
	if rec.Diff.BlockIndex != 1 {
		t.Errorf("expected diff in block 1, got block %d", rec.Diff.BlockIndex)
	}
	if rec.Diff.JSONSemanticallyEqual == nil || *rec.Diff.JSONSemanticallyEqual {
		t.Errorf("expected semantic mismatch flag=false, got %v (%q)", rec.Diff.JSONSemanticallyEqual, rec.Diff.SemanticNote)
	}
	// Streaming .json.zst reproducer files must be valid JSON blocks!
	if rec.Diff.ReproExpectedPath == "" || rec.Diff.ReproActualPath == "" {
		t.Fatalf("expected reproducer paths saved from streaming .json.zst diff: %+v", rec.Diff)
	}
	expData, err := os.ReadFile(rec.Diff.ReproExpectedPath)
	if err != nil || !json.Valid(expData) || !bytes.Contains(expData, []byte(`"lamports":1234`)) {
		t.Fatalf("invalid expected repro JSON %s (err=%v): %s", rec.Diff.ReproExpectedPath, err, string(expData))
	}
	actData, err := os.ReadFile(rec.Diff.ReproActualPath)
	if err != nil || !json.Valid(actData) || !bytes.Contains(actData, []byte(`"lamports":9999`)) {
		t.Fatalf("invalid actual repro JSON %s (err=%v): %s", rec.Diff.ReproActualPath, err, string(actData))
	}
	if rec.FailedArchivePath == "" || !existingNonEmptyFile(rec.FailedArchivePath) {
		t.Fatalf("expected preserved failed archive, got %q", rec.FailedArchivePath)
	}

	// Verify failed file list contains the failed input path.
	failedList := readFailedFileList(t, sum.FailedListPath)
	if len(failedList) != 1 || failedList[0] != inPath {
		t.Fatalf("unexpected failed file list %v, want [%s]", failedList, inPath)
	}
}

func TestConvertCorruptSourceZstAndBadJSONLogged(t *testing.T) {
	tmp := t.TempDir()
	inDir := filepath.Join(tmp, "in")
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		t.Fatal(err)
	}

	goodPath := filepath.Join(inDir, "01_good.json.zst")
	corruptZstPath := filepath.Join(inDir, "02_corrupt_zst.json.zst")
	badJSONPath := filepath.Join(inDir, "03_bad_json.json.zst")
	emptyPath := filepath.Join(inDir, "04_empty.json.zst")

	writeLegacyJSONZst(t, goodPath, makeSyntheticSolanaJSON(31, false))
	// Corrupt source zstd frame (flip bytes inside a valid zstd archive so XXH64/frame fails).
	zstValid := writeLegacyJSONZst(t, corruptZstPath, makeSyntheticSolanaJSON(32, false))
	zstValid[len(zstValid)-1] ^= 0xFF
	if err := os.WriteFile(corruptZstPath, zstValid, 0o644); err != nil {
		t.Fatal(err)
	}
	// Valid zstd containing non-JSON garbage.
	writeLegacyJSONZst(t, badJSONPath, []byte("not valid json at all"))
	// Empty 0-byte file.
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := runCLI(context.Background(), []string{
		"convert",
		"-in", inDir,
		"-out", outDir,
		"-threads", "8",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit code when 3 inputs fail\nstdout:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "total=4 ok=1 skipped=0 failed=3") {
		t.Fatalf("expected total=4 ok=1 skipped=0 failed=3, got:\n%s", stdout.String())
	}

	// Good file succeeded; bad files left no output.
	if !existingNonEmptyFile(filepath.Join(outDir, "01_good.slpk.zst")) {
		t.Fatalf("expected 01_good.slpk.zst to succeed")
	}
	for _, bad := range []string{"02_corrupt_zst.slpk.zst", "03_bad_json.slpk.zst", "04_empty.slpk.zst"} {
		if _, err := os.Stat(filepath.Join(outDir, bad)); !os.IsNotExist(err) {
			t.Fatalf("unexpected output %s for failed input", bad)
		}
	}

	recs := readErrorLogRecords(t, filepath.Join(outDir, defaultErrorLogName))
	if len(recs) != 3 {
		t.Fatalf("expected 3 error records, got %d: %+v", len(recs), recs)
	}
	stageByIn := make(map[string]ErrorStage)
	for _, r := range recs {
		if r.Command != "convert" {
			t.Errorf("expected command=convert, got %q", r.Command)
		}
		stageByIn[r.InputPath] = r.Stage
	}
	if stageByIn[corruptZstPath] != StageSourceZstd {
		t.Errorf("expected corrupt zstd stage %q, got %q", StageSourceZstd, stageByIn[corruptZstPath])
	}
	if stageByIn[badJSONPath] != StageEncode {
		t.Errorf("expected bad JSON stage %q, got %q", StageEncode, stageByIn[badJSONPath])
	}
	if stageByIn[emptyPath] != StageStat {
		t.Errorf("expected empty file stage %q, got %q", StageStat, stageByIn[emptyPath])
	}

	failedFiles := readFailedFileList(t, filepath.Join(outDir, defaultFailedListName))
	if len(failedFiles) != 3 {
		t.Fatalf("expected 3 failed files in failed list, got %v", failedFiles)
	}
}

func TestConvertChineseHelpOutput(t *testing.T) {
	for _, args := range [][]string{{"convert", "-h"}, {"help", "convert"}, {"-h"}} {
		var stdout, stderr bytes.Buffer
		if code := runCLI(context.Background(), args, &stdout, &stderr); code != 0 {
			t.Fatalf("help %v failed (code=%d): %s", args, code, stderr.String())
		}
		combined := stdout.String() + stderr.String()
		for _, want := range []string{"convert", ".json.zst", ".slpk.zst", "XXH3-128", "-threads", "-shuffle", "-fallback-log"} {
			if !strings.Contains(combined, want) {
				t.Errorf("help %v missing %q:\n%s", args, want, combined)
			}
		}
	}
}

func TestConvertShuffleOrderAndBlockFallbackExtraKeysLog(t *testing.T) {
	tmp := t.TempDir()
	inDir := filepath.Join(tmp, "in")
	outDir := filepath.Join(tmp, "out")

	// Create 20 files across multiple epoch subdirs; 1 file has an unknown top-level block key.
	sortedNames := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		rel := filepath.Join(strings.Repeat("4", 1)+string(rune('0'+(i%5))), "Solana_"+string(rune('a'+i))+".json.zst")
		raw := makeSyntheticSolanaJSON(byte(40+i), false)
		if i == 10 {
			// Inject an unknown top-level block field to trigger a block-level fallback.
			raw = bytes.Replace(raw, []byte(`"parentSlot":`), []byte(`"unknownFutureField":777,"parentSlot":`), 1)
		}
		writeLegacyJSONZst(t, filepath.Join(inDir, rel), raw)
		sortedNames = append(sortedNames, rel)
	}

	// Run with single worker (-jobs 1) and -shuffle=true so observed processing order is exact.
	var seenOrder []string
	var stdout, stderr bytes.Buffer
	sum := runBatchConvert(context.Background(), convertConfig{
		InPath:    inDir,
		OutPath:   outDir,
		Threads:   2,
		Jobs:      1,
		Recursive: true,
		Verify:    true,
		Shuffle:   true,
		Seed:      42,
		Stdout:    &stdout,
		Stderr:    &stderr,
		testBeforeEncode: func(inPath string) {
			rel, _ := filepath.Rel(inDir, inPath)
			seenOrder = append(seenOrder, rel)
		},
	})
	if !sum.ok() || sum.Succeeded != 20 || sum.Verified != 20 {
		t.Fatalf("shuffled convert failed: sum=%+v\nstdout:\n%s", sum, stdout.String())
	}
	if !strings.Contains(stdout.String(), "Order: shuffled (seed=42)") {
		t.Errorf("expected shuffled seed banner in stdout:\n%s", stdout.String())
	}
	if len(seenOrder) != 20 {
		t.Fatalf("expected 20 processed files, got %d", len(seenOrder))
	}
	// Verify the processing order is NOT identical to sorted order.
	sameAsSorted := true
	for i := 1; i < len(seenOrder); i++ {
		if seenOrder[i] < seenOrder[i-1] {
			sameAsSorted = false
			break
		}
	}
	if sameAsSorted {
		t.Fatalf("expected shuffled order to differ from sorted order: %v", seenOrder)
	}

	// Verify only the 1 file with unknownFutureField was recorded in solpack_fallbacks.jsonl,
	// with block classification and exact extra_keys=["unknownFutureField"].
	if sum.FallbackLogCount != 1 {
		t.Fatalf("expected FallbackLogCount=1, got %d", sum.FallbackLogCount)
	}
	fbRaw, err := os.ReadFile(sum.FallbackLogPath)
	if err != nil {
		t.Fatalf("read fallback log %s: %v", sum.FallbackLogPath, err)
	}
	var fbRec FallbackRecord
	if err := json.Unmarshal(bytes.TrimSpace(fbRaw), &fbRec); err != nil {
		t.Fatalf("unmarshal fallback record: %v", err)
	}
	if fbRec.BlockFallbacks != 1 || fbRec.FallbackItems != 1 || len(fbRec.Samples) != 1 {
		t.Fatalf("expected 1 block fallback sample, got %+v", fbRec)
	}
	if fbRec.Samples[0].Kind != "block" || len(fbRec.Samples[0].ExtraKeys) != 1 || fbRec.Samples[0].ExtraKeys[0] != "unknownFutureField" {
		t.Fatalf("expected extra_keys=[unknownFutureField], got %+v", fbRec.Samples[0])
	}
}
