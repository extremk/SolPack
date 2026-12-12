package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/zeebo/xxh3"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

type convertConfig struct {
	InPath             string
	OutPath            string
	Threads            int
	Jobs               int
	Verify             bool
	DisableCheck       bool
	DisableLong        bool
	LongWindowLog      int
	ErrorLogPath       string
	FailedListPath     string
	DisableFailedList  bool
	FailedDir          string
	DisableFailedDir   bool
	FallbackLogPath    string
	DisableFallbackLog bool
	Recursive          bool
	Pattern            string
	SkipExisting       bool
	DeleteSource       bool
	Shuffle            bool
	Seed               int64
	Stdout             io.Writer
	Stderr             io.Writer

	testAfterWriteTmp func(tmpPath string) error
	testBeforeEncode  func(inPath string)
}

func (c convertConfig) checksumEnabled() bool { return !c.DisableCheck }

func (c convertConfig) resolvedLongWindowLog() int {
	if c.DisableLong {
		return 0
	}
	if c.LongWindowLog == 0 {
		return zstdwrap.DefaultWindowLog
	}
	return c.LongWindowLog
}

func resolveConvertTasks(cfg convertConfig) ([]fileTask, string, error) {
	return resolveIOTasks(cfg.InPath, cfg.OutPath, cfg.Pattern, "*"+jsonZstExt, cfg.Recursive, true, oldArchiveToSlpkZstName)
}

// hashCountReader tees every decompressed byte into a streaming XXH3-128 hasher
// while tracking exact byte length and preserving any underlying read/zstd error.
type hashCountReader struct {
	r       io.Reader
	h       *xxh3.Hasher128
	n       int64
	readErr error
	sawEOF  bool
}

func (h *hashCountReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if n > 0 {
		h.n += int64(n)
		_, _ = h.h.Write(p[:n])
	}
	if err == io.EOF {
		h.sawEOF = true
	} else if err != nil && h.readErr == nil {
		h.readErr = err
	}
	return n, err
}

type convertFileOutcome struct {
	Task                  fileTask
	Skipped               bool
	Cancelled             bool
	SourceCompressedBytes int64
	RawBytes              int64
	SLPKBytes             int64
	CompressedBytes       int64
	NumFrames             int
	NumBlocks             uint32
	NumTxs                uint32
	FallbackBytes         int64
	Fallback              fallbackDetails
	OrigHash              string
	DecodedHash           string
	Verified              bool
	ReproArtifacts        int
	EncDur                time.Duration
	ZstdDur               time.Duration
	VerifyDur             time.Duration
	TotalDur              time.Duration
	Stage                 ErrorStage
	Err                   error
}

func processConvertFile(
	ctx context.Context,
	task fileTask,
	cfg convertConfig,
	perFileWorkers int,
	errLog *ErrorLogger,
	fbLog *FallbackLogger,
	failedDir string,
) (out convertFileOutcome) {
	tStart := time.Now()
	out.Task = task
	tmpPath := task.OutPath + ".tmp"
	renamed := false

	defer func() {
		out.TotalDur = time.Since(tStart)
		if r := recover(); r != nil {
			if !renamed {
				_ = os.Remove(tmpPath)
			}
			out.Stage, out.Err = StagePanic, fmt.Errorf("panic: %v", r)
			_ = errLog.Log(ErrorRecord{
				Command: "convert", Stage: StagePanic, InputPath: task.InPath, OutputPath: task.OutPath,
				SourceCompressedBytes: out.SourceCompressedBytes, RawBytes: out.RawBytes,
				SLPKBytes: out.SLPKBytes, CompressedBytes: out.CompressedBytes,
				Error: out.Err.Error(), StackTrace: string(debug.Stack()),
			})
		} else if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}
	if cfg.SkipExisting && existingNonEmptyFile(task.OutPath) {
		out.Skipped = true
		return out
	}

	logFailure := func(stage ErrorStage, err error, origHash, decHash string, decBytes int64, diff *DiffDiagnostic, failedArchivePath string) convertFileOutcome {
		out.Stage, out.Err = stage, err
		_ = errLog.Log(ErrorRecord{
			Command: "convert", Stage: stage, InputPath: task.InPath, OutputPath: task.OutPath,
			SourceCompressedBytes: out.SourceCompressedBytes, RawBytes: out.RawBytes,
			SLPKBytes: out.SLPKBytes, CompressedBytes: out.CompressedBytes,
			DecodedBytes: decBytes, OrigHash: origHash, DecodedHash: decHash,
			Error: err.Error(), Diff: diff, FailedArchivePath: failedArchivePath,
		})
		return out
	}

	// 1. Stat legacy source archive.
	st, err := os.Stat(task.InPath)
	if err != nil {
		return logFailure(StageStat, err, "", "", 0, nil, "")
	}
	if st.IsDir() {
		return logFailure(StageStat, fmt.Errorf("input path %s is a directory", task.InPath), "", "", 0, nil, "")
	}
	if st.Size() == 0 {
		return logFailure(StageStat, errors.New("empty input file (0 bytes)"), "", "", 0, nil, "")
	}
	srcIsZst := isZstOrigFile(task.InPath)
	if srcIsZst {
		out.SourceCompressedBytes = st.Size()
	}

	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}
	if cfg.testBeforeEncode != nil {
		cfg.testBeforeEncode(task.InPath)
	}

	// 2 & 3. Single-pass streaming: legacy .json.zst -> zstdwrap.StreamReader (validates
	// source RFC 8878 XXH64 checksum) -> XXH3-128 hasher + byte counter -> solpack.EncodeReader.
	// Zero temporary raw JSON on disk and zero full raw JSON buffer in RAM.
	tEnc := time.Now()
	srcRC, _, err := openOrigJSONStream(task.InPath)
	if err != nil {
		if srcIsZst {
			return logFailure(StageSourceZstd, fmt.Errorf("open source zstd stream: %w", err), "", "", 0, nil, "")
		}
		return logFailure(StageStat, err, "", "", 0, nil, "")
	}
	hcr := &hashCountReader{r: srcRC, h: newVerifyHasher()}
	bin, encErr := solpack.EncodeReader(hcr, solpack.Options{Workers: perFileWorkers})
	if encErr == nil && !hcr.sawEOF {
		// Drain to guaranteed EOF so trailing source Zstd XXH64 checksum is always verified.
		_, _ = io.Copy(io.Discard, hcr)
	}
	closeErr := srcRC.Close()
	out.EncDur = time.Since(tEnc)
	out.RawBytes = hcr.n

	if hcr.readErr != nil {
		bin = nil
		if srcIsZst {
			return logFailure(StageSourceZstd, fmt.Errorf("source zstd decompress failed: %w", hcr.readErr), "", "", 0, nil, "")
		}
		return logFailure(StageHash, fmt.Errorf("read source JSON failed: %w", hcr.readErr), "", "", 0, nil, "")
	}
	if closeErr != nil && encErr == nil {
		bin = nil
		if srcIsZst {
			return logFailure(StageSourceZstd, fmt.Errorf("close source zstd stream: %w", closeErr), "", "", 0, nil, "")
		}
		return logFailure(StageStat, closeErr, "", "", 0, nil, "")
	}
	if encErr != nil {
		bin = nil
		return logFailure(StageEncode, encErr, "", "", 0, nil, "")
	}
	if out.RawBytes == 0 {
		bin = nil
		if srcIsZst {
			return logFailure(StageSourceZstd, errors.New("decompressed source JSON is empty (0 bytes)"), "", "", 0, nil, "")
		}
		return logFailure(StageStat, errors.New("empty input file (0 bytes)"), "", "", 0, nil, "")
	}

	origHash := formatXXH3(hcr.h.Sum128())
	out.OrigHash = origHash
	out.SLPKBytes = int64(len(bin))

	ci, err := solpack.InspectSections(bin)
	if err != nil {
		bin = nil
		return logFailure(StageEncode, fmt.Errorf("inspect encoded container: %w", err), origHash, "", 0, nil, "")
	}
	if err := validateZeroBlockJSON(ci); err != nil {
		bin = nil
		return logFailure(StageEncode, err, origHash, "", 0, nil, "")
	}
	if int64(ci.OrigJSONSize) != out.RawBytes {
		gotSize := int64(ci.OrigJSONSize)
		bin = nil
		return logFailure(StageEncode, fmt.Errorf("encoded OrigJSONSize %d != decompressed source bytes %d", gotSize, out.RawBytes), origHash, "", 0, nil, "")
	}
	fbDetails := inspectFallbackDetails(ci)
	out.NumBlocks, out.NumTxs, out.FallbackBytes, out.Fallback = ci.NumBlocks, ci.NumTxs, fbDetails.TotalBytes, fbDetails
	ci = nil

	if ctx.Err() != nil {
		bin = nil
		out.Cancelled = true
		return out
	}

	// 4. Stream-compress SLPK v11 container directly into <out>.slpk.zst.tmp, then Flush + Sync + Close.
	if err := os.MkdirAll(filepath.Dir(tmpPath), 0o755); err != nil {
		bin = nil
		return logFailure(StageWrite, err, origHash, "", 0, nil, "")
	}
	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		bin = nil
		return logFailure(StageWrite, err, origHash, "", 0, nil, "")
	}
	bw := bufio.NewWriterSize(tmpFile, 1<<20)
	zcfg := solpack.DefaultStreamZstdConfig(perFileWorkers, cfg.resolvedLongWindowLog(), cfg.checksumEnabled())
	tZstd := time.Now()
	compN, compErr := solpack.CompressSLPKToWriter(bw, bin, zcfg)
	out.ZstdDur = time.Since(tZstd)
	bin = nil
	if compErr != nil {
		_ = tmpFile.Close()
		return logFailure(StageZstdCompress, compErr, origHash, "", 0, nil, "")
	}
	if err := bw.Flush(); err != nil {
		_ = tmpFile.Close()
		return logFailure(StageWrite, err, origHash, "", 0, nil, "")
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return logFailure(StageWrite, err, origHash, "", 0, nil, "")
	}
	if err := tmpFile.Close(); err != nil {
		return logFailure(StageWrite, err, origHash, "", 0, nil, "")
	}
	out.CompressedBytes, out.NumFrames = compN, 1

	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}
	if cfg.testAfterWriteTmp != nil {
		if err := cfg.testAfterWriteTmp(tmpPath); err != nil {
			return logFailure(StageWrite, fmt.Errorf("test hook: %w", err), origHash, "", 0, nil, "")
		}
	}

	// 5. Strict post-conversion verification from .tmp on disk:
	// checks Zstd XXH64 frame headers, parallel + streaming DataDog/zstd compatibility,
	// decodes back to raw JSON, and compares XXH3-128 + byte length against original JSON.
	if cfg.Verify {
		tVer := time.Now()
		vr := verifyCompressedFile(tmpPath, task.InPath, origHash, out.RawBytes, perFileWorkers, cfg.checksumEnabled(), failedDir, task.RelPath)
		out.VerifyDur = time.Since(tVer)
		if vr.Err != nil {
			var failedArchivePath string
			if failedDir != "" && shouldPreserveFailedArchive(vr.Stage) {
				if saved, saveErr := preserveFailedArchive(tmpPath, failedDir, task.RelPath, task.InPath); saveErr == nil && saved != "" {
					failedArchivePath = saved
					out.ReproArtifacts++
				}
			}
			if vr.Diff != nil {
				if vr.Diff.ReproExpectedPath != "" {
					out.ReproArtifacts++
				}
				if vr.Diff.ReproActualPath != "" {
					out.ReproArtifacts++
				}
			}
			return logFailure(vr.Stage, vr.Err, origHash, vr.DecodedHash, vr.DecodedBytes, vr.Diff, failedArchivePath)
		}
		out.NumFrames, out.DecodedHash, out.Verified = vr.NumFrames, vr.DecodedHash, true
	}

	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}

	// 6. Atomic commit: rename .tmp -> final .slpk.zst ONLY after strict verification passes.
	if err := os.Rename(tmpPath, task.OutPath); err != nil {
		return logFailure(StageRename, err, origHash, out.DecodedHash, out.RawBytes, nil, "")
	}
	renamed = true

	// Record fallback details into dedicated JSONL research log when fallback bytes > 0.
	if out.FallbackBytes > 0 && fbLog != nil {
		fbPct := 0.0
		if out.RawBytes > 0 {
			fbPct = 100.0 * float64(out.FallbackBytes) / float64(out.RawBytes)
		}
		_ = fbLog.Log(FallbackRecord{
			Command:               "convert",
			InputPath:             task.InPath,
			OutputPath:            task.OutPath,
			SourceCompressedBytes: out.SourceCompressedBytes,
			RawBytes:              out.RawBytes,
			CompressedBytes:       out.CompressedBytes,
			NumBlocks:             out.NumBlocks,
			NumTxs:                out.NumTxs,
			FallbackBytes:         out.FallbackBytes,
			FallbackPct:           fbPct,
			FallbackItems:         out.Fallback.Items,
			BlockFallbacks:        out.Fallback.BlockFallbacks,
			TxFallbacks:           out.Fallback.TxFallbacks,
			AuxFallbacks:          out.Fallback.AuxFallbacks,
			Samples:               out.Fallback.Samples,
		})
	}

	// 7. Optional delete-source ONLY after verified atomic rename succeeds (disabled by default).
	if cfg.DeleteSource {
		if err := os.Remove(task.InPath); err != nil {
			return logFailure(StageDeleteSource, err, origHash, out.DecodedHash, out.RawBytes, nil, "")
		}
	}
	return out
}

func runBatchConvert(ctx context.Context, cfg convertConfig) batchSummary {
	tWall := time.Now()
	stdout, stderr := defaultWriters(cfg.Stdout, cfg.Stderr)

	tasks, outRoot, err := resolveConvertTasks(cfg)
	errLogPath, failedListPath, failedDir := resolveTrackingPaths(
		cfg.ErrorLogPath, cfg.FailedListPath, cfg.DisableFailedList,
		cfg.FailedDir, cfg.DisableFailedDir, outRoot,
	)
	fbLogPath := resolveFallbackLogPath(cfg.FallbackLogPath, cfg.DisableFallbackLog, errLogPath, outRoot)
	summary := batchSummary{
		ErrorLogPath:    errLogPath,
		FailedListPath:  failedListPath,
		FailedDir:       failedDir,
		FallbackLogPath: fbLogPath,
	}

	errLog, logInitErr := NewErrorLoggerWithFailedList(errLogPath, failedListPath)
	if logInitErr != nil {
		fmt.Fprintf(stderr, "error: initialize error log %s: %v\n", errLogPath, logInitErr)
		summary.Failed, summary.Duration = 1, time.Since(tWall)
		return summary
	}
	defer func() {
		if cerr := errLog.Close(); cerr != nil {
			fmt.Fprintf(stderr, "warning: close error log %s: %v\n", errLogPath, cerr)
		}
	}()

	fbLog := NewFallbackLogger(fbLogPath)
	defer func() {
		if cerr := fbLog.Close(); cerr != nil {
			fmt.Fprintf(stderr, "warning: close fallback log %s: %v\n", fbLogPath, cerr)
		}
	}()

	if err != nil {
		_ = errLog.Log(ErrorRecord{Command: "convert", Stage: StageStat, InputPath: cfg.InPath, Error: err.Error()})
		fmt.Fprintf(stderr, "error: discover legacy archives from %s: %v\n", cfg.InPath, err)
		summary.Failed, summary.ErrorCount, summary.FailedFileCount, summary.Duration = 1, errLog.Count(), errLog.FailedFileCount(), time.Since(tWall)
		return summary
	}
	if outRoot != "" {
		if err := os.MkdirAll(outRoot, 0o755); err != nil {
			_ = errLog.Log(ErrorRecord{Command: "convert", Stage: StageWrite, InputPath: cfg.InPath, OutputPath: outRoot, Error: err.Error()})
			fmt.Fprintf(stderr, "error: create output dir %s: %v\n", outRoot, err)
			summary.Failed, summary.ErrorCount, summary.FailedFileCount, summary.Duration = 1, errLog.Count(), errLog.FailedFileCount(), time.Since(tWall)
			return summary
		}
	}

	totalThreads, fileJobs, perFileWorkers := resolveThreadPlan(cfg.Threads, cfg.Jobs, len(tasks))
	vStr, _ := zstdwrap.Version()
	numCPU := runtime.NumCPU()
	longDesc := "off"
	if longW := cfg.resolvedLongWindowLog(); longW > 0 {
		longDesc = fmt.Sprintf("%d (%s)", longW, formatWindowSize(uint64(1)<<uint(longW)))
	}
	if !cfg.Verify {
		fmt.Fprintf(stderr, "[WARNING] -verify=false: post-conversion xxHash (XXH3-128) verification disabled\n")
	}

	orderDesc := "sorted"
	if cfg.Shuffle {
		usedSeed := shuffleTasks(tasks, cfg.Seed)
		orderDesc = fmt.Sprintf("shuffled (seed=%d)", usedSeed)
	}

	fmt.Fprintf(stdout, "=== solpack v%d Convert (.json.zst -> .slpk.zst | libzstd %s, stream L%d %s, long=%s, check=%v) ===\n",
		solpack.FormatVersion, vStr, zstdwrap.TargetLevel, zstdwrap.TargetStrategy, longDesc, cfg.checksumEnabled())
	fmt.Fprintf(stdout, "Input:  %s (%d file(s)) | Order: %s\n", cfg.InPath, len(tasks), orderDesc)
	fmt.Fprintf(stdout, "Output: %s | CPU: %d logical (auto=%d) | Threads: %d (%d jobs x %d workers/file) | Verify: %v | xxHash: %s\n",
		outRoot, numCPU, defaultThreadsForCPU(numCPU), totalThreads, fileJobs, perFileWorkers, cfg.Verify, xxhashLabel())
	if fbLogPath != "" {
		fmt.Fprintf(stdout, "ErrLog: %s | FallbackLog: %s\n", errLogPath, fbLogPath)
	} else {
		fmt.Fprintf(stdout, "ErrLog: %s\n", errLogPath)
	}

	if len(tasks) == 0 {
		fmt.Fprintf(stdout, "No matching files found.\n")
		summary.Duration = time.Since(tWall)
		return summary
	}

	summary.TotalFiles = len(tasks)
	var printMu, sumMu sync.Mutex
	runFileWorkers(ctx, tasks, fileJobs,
		func() { sumMu.Lock(); summary.Cancelled++; sumMu.Unlock() },
		func(idx int64, task fileTask) {
			res := processConvertFile(ctx, task, cfg, perFileWorkers, errLog, fbLog, failedDir)

			sumMu.Lock()
			switch {
			case res.Cancelled:
				summary.Cancelled++
			case res.Skipped:
				summary.Skipped++
			case res.Err != nil:
				summary.Failed++
				summary.ReproArtifacts += res.ReproArtifacts
			default:
				summary.Succeeded++
				if res.Verified {
					summary.Verified++
				}
				summary.TotalSourceBytes += res.SourceCompressedBytes
				summary.TotalRawBytes += res.RawBytes
				summary.TotalSLPKBytes += res.SLPKBytes
				summary.TotalCompressedBytes += res.CompressedBytes
				if res.FallbackBytes > 0 {
					summary.TotalFallbackBytes += res.FallbackBytes
					summary.FilesWithFallback++
				}
			}
			sumMu.Unlock()

			printMu.Lock()
			switch {
			case res.Cancelled:
				fmt.Fprintf(stdout, "[%d/%d] CANCEL %s (interrupted; cleaned .tmp)\n", idx, len(tasks), task.RelPath)
			case res.Skipped:
				fmt.Fprintf(stdout, "[%d/%d] SKIP   %s (output exists)\n", idx, len(tasks), task.RelPath)
			case res.Err != nil:
				fmt.Fprintf(stdout, "[%d/%d] FAIL   %s [stage=%s]: %v\n", idx, len(tasks), task.RelPath, res.Stage, res.Err)
			default:
				rawRatio, oldRatio := 0.0, 0.0
				if res.CompressedBytes > 0 {
					rawRatio = float64(res.RawBytes) / float64(res.CompressedBytes)
					if res.SourceCompressedBytes > 0 {
						oldRatio = float64(res.SourceCompressedBytes) / float64(res.CompressedBytes)
					}
				}
				verStr := "xxh3=SKIP(verify=false)"
				if res.Verified {
					verStr = fmt.Sprintf("xxh3=OK(%s) verify=%v", shortHash(res.DecodedHash, 12), res.VerifyDur.Round(time.Millisecond))
				}
				fbStr := ""
				if res.FallbackBytes > 0 {
					fbStr = fmt.Sprintf(" | fallback=%d B", res.FallbackBytes)
				}
				if res.SourceCompressedBytes > 0 {
					fmt.Fprintf(stdout, "[%d/%d] OK     %s | old=%.2f MiB raw=%.2f MiB -> new=%.2f MiB (old->new %.2fx, raw->new %.2fx, %df) | %s | enc=%v zstd=%v tot=%v%s\n",
						idx, len(tasks), task.RelPath,
						mib64(res.SourceCompressedBytes), mib64(res.RawBytes), mib64(res.CompressedBytes),
						oldRatio, rawRatio, res.NumFrames,
						verStr, res.EncDur.Round(time.Millisecond), res.ZstdDur.Round(time.Millisecond),
						res.TotalDur.Round(time.Millisecond), fbStr)
				} else {
					fmt.Fprintf(stdout, "[%d/%d] OK     %s | raw=%.2f MiB -> new=%.2f MiB (%.2fx, %df) | %s | enc=%v zstd=%v tot=%v%s\n",
						idx, len(tasks), task.RelPath,
						mib64(res.RawBytes), mib64(res.CompressedBytes), rawRatio, res.NumFrames,
						verStr, res.EncDur.Round(time.Millisecond), res.ZstdDur.Round(time.Millisecond),
						res.TotalDur.Round(time.Millisecond), fbStr)
				}
			}
			printMu.Unlock()
		},
	)

	summary.Duration, summary.ErrorCount, summary.FailedFileCount, summary.FallbackLogCount =
		time.Since(tWall), errLog.Count(), errLog.FailedFileCount(), fbLog.Count()

	fmt.Fprintf(stdout, "\n--- Convert Summary ---\n")
	fmt.Fprintf(stdout, "Files:            total=%d ok=%d skipped=%d failed=%d cancelled=%d\n",
		summary.TotalFiles, summary.Succeeded, summary.Skipped, summary.Failed, summary.Cancelled)
	if cfg.Verify {
		fmt.Fprintf(stdout, "xxHash Verified:  %d/%d\n", summary.Verified, summary.TotalFiles)
	} else {
		fmt.Fprintf(stdout, "xxHash Verified:  %d/%d (disabled via -verify=false)\n", summary.Verified, summary.TotalFiles)
	}
	if summary.TotalSourceBytes > 0 && summary.TotalCompressedBytes > 0 {
		oldRatio := float64(summary.TotalSourceBytes) / float64(summary.TotalCompressedBytes)
		savedPct := 100.0 * float64(summary.TotalSourceBytes-summary.TotalCompressedBytes) / float64(summary.TotalSourceBytes)
		fmt.Fprintf(stdout, "Archive Size:     %.2f MiB (%d B) -> %.2f MiB (%d B) | ratio=%.3fx (saved %.2f%%)\n",
			mib64(summary.TotalSourceBytes), summary.TotalSourceBytes,
			mib64(summary.TotalCompressedBytes), summary.TotalCompressedBytes, oldRatio, savedPct)
	}
	if summary.TotalRawBytes > 0 && summary.TotalCompressedBytes > 0 {
		ratio := float64(summary.TotalRawBytes) / float64(summary.TotalCompressedBytes)
		pct := 100.0 * float64(summary.TotalCompressedBytes) / float64(summary.TotalRawBytes)
		rate := 0.0
		if summary.Duration.Seconds() > 0 {
			rate = mib64(summary.TotalRawBytes) / summary.Duration.Seconds()
		}
		fmt.Fprintf(stdout, "Raw JSON Size:    %.2f MiB (%d B) -> %.2f MiB (%d B) | ratio=%.3fx (%.2f%% raw)\n",
			mib64(summary.TotalRawBytes), summary.TotalRawBytes,
			mib64(summary.TotalCompressedBytes), summary.TotalCompressedBytes, ratio, pct)
		fmt.Fprintf(stdout, "Throughput:       %v (%.1f MiB/s raw)\n", summary.Duration.Round(time.Millisecond), rate)
	} else {
		fmt.Fprintf(stdout, "Elapsed:          %v\n", summary.Duration.Round(time.Millisecond))
	}
	if summary.TotalFallbackBytes > 0 {
		fmt.Fprintf(stdout, "Fallbacks:        %d B across %d file(s)\n", summary.TotalFallbackBytes, summary.FilesWithFallback)
		if summary.FallbackLogPath != "" && summary.FallbackLogCount > 0 {
			fmt.Fprintf(stdout, "Fallback Log:     %s (%d file(s) recorded)\n", summary.FallbackLogPath, summary.FallbackLogCount)
		}
	} else {
		fmt.Fprintf(stdout, "Fallbacks:        0 B\n")
	}
	printErrorSummary(stdout, summary)
	return summary
}
