package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	ddzstd "github.com/DataDog/zstd"
	"solpack/internal/zstdwrap"
)

func runCase(name string, raw []byte, rawSHA string, decompBuf []byte, cfg zstdwrap.Config) (zstdwrap.BenchResult, error) {
	req, err := zstdwrap.InspectConfiguredParams(cfg)
	if err != nil {
		return zstdwrap.BenchResult{}, fmt.Errorf("%s: inspect params: %w", name, err)
	}

	t0 := time.Now()
	compressed, err := zstdwrap.CompressWithConfig(nil, raw, cfg)
	compDur := time.Since(t0)
	if err != nil {
		return zstdwrap.BenchResult{}, fmt.Errorf("%s: compress: %w", name, err)
	}

	t1 := time.Now()
	n, err := ddzstd.DecompressInto(decompBuf, compressed)
	decompDur := time.Since(t1)
	if err != nil {
		return zstdwrap.BenchResult{}, fmt.Errorf("%s: decompress via DataDog/zstd: %w", name, err)
	}
	if n != len(raw) {
		return zstdwrap.BenchResult{}, fmt.Errorf("%s: decompressed size mismatch: got %d want %d", name, n, len(raw))
	}

	sum := sha256.Sum256(decompBuf[:n])
	rtSHA := hex.EncodeToString(sum[:])
	matched := rtSHA == rawSHA

	rawLen := int64(len(raw))
	compLen := int64(len(compressed))
	rawMiB := float64(rawLen) / (1024 * 1024)

	res := zstdwrap.BenchResult{
		Config:           cfg,
		RawBytes:         rawLen,
		CompressedBytes:  compLen,
		Ratio:            float64(rawLen) / float64(compLen),
		PercentOfRaw:     100.0 * float64(compLen) / float64(rawLen),
		CompressTime:     compDur,
		DecompressTime:   decompDur,
		CompressMBps:     rawMiB / compDur.Seconds(),
		DecompressMBps:   rawMiB / decompDur.Seconds(),
		RawSHA256:        rawSHA,
		RoundtripSHA256:  rtSHA,
		RoundtripMatched: matched,
	}

	fmt.Printf("%-36s | cfg=(L=%d,S=%s,W=%d,OV=%d) | comp=%12d B (%6.2f MiB) | ratio=%6.3fx (%5.2f%%) | comp=%7.2fs (%7.1f MiB/s) | decomp=%6.2fs (%8.1f MiB/s) | sha256_ok=%v\n",
		name,
		req.Level, req.Strategy, req.NbWorkers, req.OverlapLog,
		res.CompressedBytes, float64(res.CompressedBytes)/(1024*1024),
		res.Ratio, res.PercentOfRaw,
		res.CompressTime.Seconds(), res.CompressMBps,
		res.DecompressTime.Seconds(), res.DecompressMBps,
		res.RoundtripMatched,
	)
	if !matched {
		return res, fmt.Errorf("%s: SHA-256 mismatch: raw=%s rt=%s", name, rawSHA, rtSHA)
	}
	return res, nil
}

func main() {
	filePath := flag.String("file", "", "path to input JSON file (required)")
	mode := flag.String("mode", "all", "benchmark mode: all | lazy15 | lazy15-mt")
	workers := flag.Int("workers", 32, "max worker count for MT tests")
	flag.Parse()
	if *filePath == "" {
		fmt.Fprintln(os.Stderr, "error: -file is required")
		flag.Usage()
		os.Exit(1)
	}

	vStr, vNum := zstdwrap.Version()
	fmt.Printf("=== Zstd Baseline Benchmark (github.com/DataDog/zstd) ===\n")
	fmt.Printf("Runtime: %s %s/%s (NumCPU=%d)\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	fmt.Printf("libzstd: %s (%d) | ZSTD_MULTITHREAD=%v\n", vStr, vNum, zstdwrap.SupportsMultithread())

	tRead := time.Now()
	raw, err := os.ReadFile(*filePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", *filePath, err)
		os.Exit(1)
	}
	readDur := time.Since(tRead)
	rawSHA := zstdwrap.SHA256Hex(raw)
	fmt.Printf("Input:   %s\n", *filePath)
	fmt.Printf("RawSize: %d bytes (%.2f MiB) [read in %v]\n", len(raw), float64(len(raw))/(1024*1024), readDur.Round(time.Millisecond))
	fmt.Printf("SHA-256: %s\n\n", rawSHA)

	// Print exact resolved parameters for level 15 default vs level 15 lazy
	pDef := zstdwrap.ResolveParams(15, zstdwrap.StrategyDefault, uint64(len(raw)))
	pLazy := zstdwrap.ResolveParams(15, zstdwrap.StrategyLazy, uint64(len(raw)))
	fmt.Printf("Resolved Params (srcSize=%d):\n", len(raw))
	fmt.Printf("  Level 15 default: windowLog=%d (%d B = %d MiB), chainLog=%d, hashLog=%d, searchLog=%d, minMatch=%d, targetLength=%d, strategy=%s(%d)\n",
		pDef.WindowLog, pDef.WindowBytes, pDef.WindowBytes>>20, pDef.ChainLog, pDef.HashLog, pDef.SearchLog, pDef.MinMatch, pDef.TargetLength, pDef.Strategy, int(pDef.Strategy))
	fmt.Printf("  Level 15 lazy:    windowLog=%d (%d B = %d MiB), chainLog=%d, hashLog=%d, searchLog=%d, minMatch=%d, targetLength=%d, strategy=%s(%d)\n\n",
		pLazy.WindowLog, pLazy.WindowBytes, pLazy.WindowBytes>>20, pLazy.ChainLog, pLazy.HashLog, pLazy.SearchLog, pLazy.MinMatch, pLazy.TargetLength, pLazy.Strategy, int(pLazy.Strategy))

	decompBuf := make([]byte, len(raw))

	type benchCase struct {
		name string
		cfg  zstdwrap.Config
	}
	var cases []benchCase

	switch *mode {
	case "lazy15":
		cases = []benchCase{
			{"target: L15 lazy (ST, W=0)", zstdwrap.DefaultLazy15Config()},
		}
	case "lazy15-mt":
		cases = []benchCase{
			{fmt.Sprintf("L15 lazy (MT, W=%d)", *workers), zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyLazy, NbWorkers: *workers}},
		}
	case "all":
		cases = []benchCase{
			{"target: L15 lazy (ST, W=0)", zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyLazy, NbWorkers: 0}},
			{"L15 lazy (MT, W=1, defOV=6)", zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyLazy, NbWorkers: 1}},
			{"L15 lazy (MT, W=16, defOV=6)", zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyLazy, NbWorkers: 16}},
			{fmt.Sprintf("L15 lazy (MT, W=%d, defOV=6)", *workers), zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyLazy, NbWorkers: *workers}},
			{fmt.Sprintf("L15 lazy (MT, W=%d, fullOV=9)", *workers), zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyLazy, NbWorkers: *workers, OverlapLog: 9}},
			{"ref: L15 default/btlazy2 (ST, W=0)", zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyDefault, NbWorkers: 0}},
			{fmt.Sprintf("ref: L15 default/btlazy2 (MT, W=%d)", *workers), zstdwrap.Config{Level: 15, Strategy: zstdwrap.StrategyDefault, NbWorkers: *workers}},
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown mode: %s\n", *mode)
		os.Exit(1)
	}

	var stBytes int64
	for _, tc := range cases {
		res, err := runCase(tc.name, raw, rawSHA, decompBuf, tc.cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			os.Exit(1)
		}
		if tc.cfg.Strategy == zstdwrap.StrategyLazy && tc.cfg.NbWorkers == 0 {
			stBytes = res.CompressedBytes
		} else if stBytes > 0 {
			delta := res.CompressedBytes - stBytes
			pct := 100.0 * float64(delta) / float64(stBytes)
			fmt.Printf("    -> delta vs L15 lazy ST: %+d bytes (%+.4f%%)\n", delta, pct)
		}
	}
}
