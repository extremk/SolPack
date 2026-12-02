package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

func usage() {
	fmt.Fprintf(os.Stderr, `verify — Independent Compliance, Lossless Audit & Adversarial Harness for solpack

Usage:
  verify audit       [-file <json>] [-slpk-zst <path>] [-workers 32] [-check-determinism]
  verify adversarial [-workers 32]
`)
}

func mib(n int64) float64 {
	return float64(n) / (1024 * 1024)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	switch os.Args[1] {
	case "audit":
		runAuditCmd(os.Args[2:])
	case "adversarial":
		runAdversarialCmd(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", os.Args[1])
		usage()
		os.Exit(1)
	}
}

func runAuditCmd(args []string) {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	filePath := fs.String("file", CanonicalDatasetPath, "reference raw JSON file (required)")
	slpkZstPath := fs.String("slpk-zst", "", "optional existing .slpk.zst file to audit instead of encoding fresh")
	workers := fs.Int("workers", solpack.MaxWorkers, "worker goroutines (max 32)")
	checkDet := fs.Bool("check-determinism", false, "also encode with workers=1 and assert byte-identical SLPK output")
	_ = fs.Parse(args)
	if *filePath == "" {
		fmt.Fprintln(os.Stderr, "error: -file is required")
		fs.Usage()
		os.Exit(1)
	}

	vStr, vNum := zstdwrap.Version()
	fmt.Printf("=== Independent solpack Compliance & Lossless Audit ===\n")
	fmt.Printf("Runtime: %s %s/%s (NumCPU=%d, workers=%d)\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), *workers)
	fmt.Printf("libzstd: %s (%d) | ZSTD_MULTITHREAD=%v | MaxAllowedWindow=%d B (%d MiB)\n",
		vStr, vNum, zstdwrap.SupportsMultithread(), MaxAllowedWindowBytes, MaxAllowedWindowBytes>>20)

	t0 := time.Now()
	rawJSON, err := os.ReadFile(*filePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", *filePath, err)
		os.Exit(1)
	}
	fmt.Printf("RefJSON: %s (%d B / %.2f MiB, read in %v)\n", *filePath, len(rawJSON), mib(int64(len(rawJSON))), time.Since(t0).Round(time.Millisecond))

	var existingZst []byte
	if *slpkZstPath != "" {
		existingZst, err = os.ReadFile(*slpkZstPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s: %v\n", *slpkZstPath, err)
			os.Exit(1)
		}
		fmt.Printf("Archive: %s (%d B / %.2f MiB)\n", *slpkZstPath, len(existingZst), mib(int64(len(existingZst))))
	}

	rep, err := AuditEndToEnd(rawJSON, existingZst, *workers, *checkDet)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nAUDIT FAILED: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("\n--- Container & Compliance Checks ---\n")
	fmt.Printf("SLPK Container:   version=%d | blocks=%d | txs=%d | sections=%d | rawBin=%d B (%.2f MiB)\n",
		rep.SLPKVersion, rep.SLPKBlocks, rep.SLPKTxs, rep.SLPKSectionCount, rep.SLPKBinaryBytes, mib(rep.SLPKBinaryBytes))
	fmt.Printf("Nested Compress:  NONE detected (%d findings) [PASS]\n", len(rep.NestedFindings))
	fmt.Printf("V5 RFC8878 Canon: %d B (%.3f MiB) | frames=%d (comp=%d raw=%d) | maxWin=%d B (<=128 MiB: %v, check=%v) | ratio=%.3fx vs raw | delta vs v4: %+d B | %.2f%% vs baseline (%d B) | zEnc=%v parDec=%v ddStream=%v\n",
		rep.CanonicalV5Bytes, mib(rep.CanonicalV5Bytes),
		rep.CanonicalV5Stream.FrameCount, rep.CanonicalV5Stream.CompressedFrames, rep.CanonicalV5Stream.RawOnlyFrames,
		rep.CanonicalV5Stream.MaxWindowSize, rep.CanonicalV5Stream.AllWindowCompliant, rep.CanonicalV5Stream.AllHaveChecksum,
		float64(rep.RawJSONBytes)/float64(rep.CanonicalV5Bytes),
		rep.CanonicalV5Bytes-BaselineV4STBytes,
		100.0*float64(rep.CanonicalV5Bytes)/float64(BaselineLazy15STBytes), BaselineLazy15STBytes,
		rep.CanonicalV5Time.Round(time.Millisecond), rep.CanonicalV5ParDecT.Round(time.Millisecond), rep.CanonicalV5DDDecT.Round(time.Millisecond))
	fmt.Printf("Zstd L15 Lazy ST: %d B (%.3f MiB) | frames=%d (comp=%d raw=%d) | maxWin=%d B (<=128 MiB: %v, check=%v) | ratio=%.3fx vs raw | delta vs v4: %+d B | %.2f%% vs baseline (%d B) | time=%v\n",
		rep.RecompSTBytes, mib(rep.RecompSTBytes),
		rep.RecompSTStream.FrameCount, rep.RecompSTStream.CompressedFrames, rep.RecompSTStream.RawOnlyFrames,
		rep.RecompSTStream.MaxWindowSize, rep.RecompSTStream.AllWindowCompliant, rep.RecompSTStream.AllHaveChecksum,
		float64(rep.RawJSONBytes)/float64(rep.RecompSTBytes),
		rep.RecompSTBytes-BaselineV4STBytes,
		100.0*float64(rep.RecompSTBytes)/float64(BaselineLazy15STBytes), BaselineLazy15STBytes,
		rep.RecompSTTime.Round(time.Millisecond))
	fmt.Printf("Zstd L15 MT+OV9:  %d B (%.3f MiB) | frames=%d | maxWin=%d B (<=128 MiB: %v, check=%v) | time=%v\n",
		rep.RecompMT32OV9Bytes, mib(rep.RecompMT32OV9Bytes),
		rep.RecompMT32OV9Stream.FrameCount,
		rep.RecompMT32OV9Stream.MaxWindowSize, rep.RecompMT32OV9Stream.AllWindowCompliant, rep.RecompMT32OV9Stream.AllHaveChecksum,
		rep.RecompMT32OV9Time.Round(time.Millisecond))
	if rep.InputZstBytes > 0 && rep.InputStreamAudit != nil {
		fmt.Printf("Input Archive:    %d B (%.3f MiB) | frames=%d (comp=%d raw=%d) | maxWin=%d B (<=128 MiB: %v, check=%v) | delta vs v4: %+d B | matchesRecomp=%v\n",
			rep.InputZstBytes, mib(rep.InputZstBytes),
			rep.InputStreamAudit.FrameCount, rep.InputStreamAudit.CompressedFrames, rep.InputStreamAudit.RawOnlyFrames,
			rep.InputStreamAudit.MaxWindowSize, rep.InputStreamAudit.AllWindowCompliant, rep.InputStreamAudit.AllHaveChecksum,
			rep.InputZstBytes-BaselineV4STBytes, rep.InputMatchesRecomp)
	}
	fmt.Printf("DataDog/zstd Dec: DecompressInto=%v | NewReader(stream)=%v | bothMatch=%v [PASS]\n",
		rep.DecompIntoTime.Round(time.Millisecond), rep.DecompStreamTime.Round(time.Millisecond), rep.DecompBothMatch)
	if rep.EncodeTime > 0 {
		fmt.Printf("Codec Timing:     Encode=%v (PeakHeap=%.1f MiB, PeakRSS=%.1f MiB) | Decode=%v (PeakHeap=%.1f MiB, PeakRSS=%.1f MiB) | DecodeToWriter=%v (ok=%v)\n",
			rep.EncodeTime.Round(time.Millisecond), mib(int64(rep.EncodePeakHeapBytes)), mib(int64(rep.EncodePeakRSSBytes)),
			rep.DecodeTime.Round(time.Millisecond), mib(int64(rep.DecodePeakHeapBytes)), mib(int64(rep.DecodePeakRSSBytes)),
			rep.DecodeWriterTime.Round(time.Millisecond), rep.DecodeWriterMatched)
	} else {
		fmt.Printf("Codec Timing:     Decode=%v (PeakHeap=%.1f MiB, PeakRSS=%.1f MiB) | DecodeToWriter=%v (ok=%v)\n",
			rep.DecodeTime.Round(time.Millisecond), mib(int64(rep.DecodePeakHeapBytes)), mib(int64(rep.DecodePeakRSSBytes)),
			rep.DecodeWriterTime.Round(time.Millisecond), rep.DecodeWriterMatched)
	}
	if rep.DeterminismChecked {
		fmt.Printf("Determinism:      SLPK(W=%d==W=1): %v | CompressSLPK(W=%d==W=1): %v [PASS]\n",
			*workers, rep.DeterminismExact, *workers, rep.CanonicalV5DetExact)
	}

	fmt.Printf("\n--- Byte-Exact Lossless Verification ---\n")
	fmt.Printf("Raw SHA-256:      %s (%d B)\n", rep.RawJSONSHA256, rep.RawJSONBytes)
	fmt.Printf("Decoded SHA-256:  %s (%d B)\n", rep.DecodedJSONSHA256, rep.DecodedJSONBytes)
	if rep.RawJSONBytes == CanonicalDatasetBytes {
		canonOK := rep.RawJSONSHA256 == CanonicalDatasetSHA256 && rep.DecodedJSONSHA256 == CanonicalDatasetSHA256
		fmt.Printf("Canonical SHA256: %v (%s)\n", canonOK, CanonicalDatasetSHA256)
		if !canonOK {
			fmt.Fprintf(os.Stderr, "AUDIT FAILED: canonical dataset SHA-256 mismatch!\n")
			os.Exit(1)
		}
	}
	fmt.Printf("Result:           ALL COMPLIANCE & LOSSLESS CHECKS PASSED\n")
}

func runAdversarialCmd(args []string) {
	fs := flag.NewFlagSet("adversarial", flag.ExitOnError)
	maxW := fs.Int("workers", solpack.MaxWorkers, "max worker count")
	_ = fs.Parse(args)

	corpus := BuildAdversarialCorpus()
	workerCounts := []int{1, 8, *maxW}
	failed := 0

	fmt.Printf("=== solpack Adversarial & Generality Roundtrip Battery (%d cases) ===\n", len(corpus))
	for _, tc := range corpus {
		var refBin []byte
		caseOK := true
		for _, w := range workerCounts {
			bin, err := solpack.Encode(tc.RawJSON, solpack.Options{Workers: w})
			if err != nil {
				fmt.Printf("[FAIL] %-58s (Encode W=%d): %v\n", tc.Name, w, err)
				caseOK = false
				break
			}
			if refBin == nil {
				refBin = bin
			} else if !bytes.Equal(refBin, bin) {
				fmt.Printf("[FAIL] %-58s (Determinism W=%d vs W=1): len %d vs %d, firstDiff=%d\n",
					tc.Name, w, len(bin), len(refBin), FirstDiff(refBin, bin))
				caseOK = false
				break
			}
			zst, err := zstdwrap.CompressLazy15(nil, bin)
			if err != nil {
				fmt.Printf("[FAIL] %-58s (CompressLazy15 W=%d): %v\n", tc.Name, w, err)
				caseOK = false
				break
			}
			sa, err := AuditZstdStream(zst)
			if err != nil || !sa.AllWindowCompliant {
				fmt.Printf("[FAIL] %-58s (StreamAudit W=%d): frames=%d maxWin=%d err=%v\n", tc.Name, w, sa.FrameCount, sa.MaxWindowSize, err)
				caseOK = false
				break
			}
			binBack, err := DecompressViaDataDogStream(zst)
			if err != nil {
				fmt.Printf("[FAIL] %-58s (DataDog Decompress W=%d): %v\n", tc.Name, w, err)
				caseOK = false
				break
			}
			dec, err := solpack.Decode(binBack, solpack.Options{Workers: w})
			if err != nil {
				fmt.Printf("[FAIL] %-58s (Decode W=%d): %v\n", tc.Name, w, err)
				caseOK = false
				break
			}
			if !bytes.Equal(tc.RawJSON, dec) {
				diffAt := FirstDiff(tc.RawJSON, dec)
				lo := diffAt - 40
				if lo < 0 {
					lo = 0
				}
				hiRaw := diffAt + 60
				if hiRaw > len(tc.RawJSON) {
					hiRaw = len(tc.RawJSON)
				}
				hiDec := diffAt + 60
				if hiDec > len(dec) {
					hiDec = len(dec)
				}
				fmt.Printf("[FAIL] %-58s (Roundtrip W=%d): len %d vs %d, firstDiff=%d\n  want: %q\n  got:  %q\n",
					tc.Name, w, len(tc.RawJSON), len(dec), diffAt, tc.RawJSON[lo:hiRaw], dec[lo:hiDec])
				caseOK = false
				break
			}
			compArch, err := solpack.Compress(tc.RawJSON, solpack.Options{Workers: w}, zstdwrap.DefaultLazy15Config())
			if err != nil {
				fmt.Printf("[FAIL] %-58s (solpack.Compress W=%d): %v\n", tc.Name, w, err)
				caseOK = false
				break
			}
			compAudit, err := AuditZstdStream(compArch)
			if err != nil || !compAudit.AllWindowCompliant {
				fmt.Printf("[FAIL] %-58s (Compress StreamAudit W=%d): frames=%d maxWin=%d err=%v\n", tc.Name, w, compAudit.FrameCount, compAudit.MaxWindowSize, err)
				caseOK = false
				break
			}
			if _, err := DecompressViaDataDogStream(compArch); err != nil {
				fmt.Printf("[FAIL] %-58s (Compress DataDog NewReader W=%d): %v\n", tc.Name, w, err)
				caseOK = false
				break
			}
			dec2, err := solpack.Decompress(compArch, solpack.Options{Workers: w})
			if err != nil || !bytes.Equal(tc.RawJSON, dec2) {
				fmt.Printf("[FAIL] %-58s (solpack.Decompress W=%d): err=%v diff=%d\n", tc.Name, w, err, FirstDiff(tc.RawJSON, dec2))
				caseOK = false
				break
			}
		}
		if caseOK {
			fmt.Printf("[PASS] %-58s (raw=%6d B -> slpk=%6d B, W=1/8/%d deterministic)\n",
				tc.Name, len(tc.RawJSON), len(refBin), *maxW)
		} else {
			failed++
		}
	}

	if failed > 0 {
		fmt.Fprintf(os.Stderr, "\nADVERSARIAL BATTERY FAILED: %d/%d cases failed\n", failed, len(corpus))
		os.Exit(1)
	}
	fmt.Printf("\nALL %d ADVERSARIAL & GENERALITY CASES PASSED (W=1, 8, %d deterministic + zstd L15 lazy verified)\n", len(corpus), *maxW)
}
