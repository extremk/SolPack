package main

import (
	"bufio"
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

const (
	slpkZstExt             = ".slpk.zst"
	jsonZstExt             = ".json.zst"
	parallelDecompMaxBytes = 256 << 20 // use fast parallel frame decompression up to 256 MiB compressed
)

// defaultThreadsForCPU returns half of the logical CPU count (minimum 1),
// matching physical core count on SMT/HyperThreading systems.
func defaultThreadsForCPU(numCPU int) int  { return max(numCPU/2, 1) }
func defaultThreads() int                  { return defaultThreadsForCPU(runtime.NumCPU()) }
func maxBatchThreadsForCPU(numCPU int) int { return max(numCPU, solpack.MaxWorkers) }

func clampThreadsForCPU(t, numCPU int) int {
	if t <= 0 {
		return defaultThreadsForCPU(numCPU)
	}
	return min(t, maxBatchThreadsForCPU(numCPU))
}

func clampThreads(t int) int { return clampThreadsForCPU(t, runtime.NumCPU()) }

// resolveThreadPlanForCPU computes memory-safe concurrency parameters from -threads,
// -jobs (0 = auto), discovered file count, and logical CPU count.
func resolveThreadPlanForCPU(threads, jobs, numFiles, numCPU int) (totalThreads, fileJobs, perFileWorkers int) {
	totalThreads = clampThreadsForCPU(threads, numCPU)
	maxT := maxBatchThreadsForCPU(numCPU)
	numFiles = max(numFiles, 1)
	if jobs > 0 {
		fileJobs = min(max(jobs, 1), min(numFiles, maxT))
	} else if numFiles <= 1 {
		fileJobs = 1
	} else {
		fileJobs = min(max(totalThreads/4, 1), numFiles)
	}
	perFileWorkers = min(max(totalThreads/fileJobs, 1), solpack.MaxWorkers)
	return totalThreads, fileJobs, perFileWorkers
}

func resolveThreadPlan(threads, jobs, numFiles int) (totalThreads, fileJobs, perFileWorkers int) {
	return resolveThreadPlanForCPU(threads, jobs, numFiles, runtime.NumCPU())
}

func formatWindowSize(bytes uint64) string {
	switch {
	case bytes >= 1<<30 && bytes%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", bytes>>30)
	case bytes >= 1<<20 && bytes%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", bytes>>20)
	case bytes >= 1<<10 && bytes%(1<<10) == 0:
		return fmt.Sprintf("%d KiB", bytes>>10)
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

type fileTask struct {
	InPath   string
	OutPath  string
	OrigPath string // used by verify
	RelPath  string
}

type compressConfig struct {
	InPath            string
	OutPath           string
	Threads           int
	Jobs              int
	Verify            bool
	DisableCheck      bool
	DisableLong       bool
	LongWindowLog     int
	ErrorLogPath      string
	FailedListPath    string
	DisableFailedList bool
	FailedDir         string
	DisableFailedDir  bool
	Recursive         bool
	Pattern           string
	SkipExisting      bool
	DeleteSource      bool
	Stdout            io.Writer
	Stderr            io.Writer

	testAfterWriteTmp func(tmpPath string) error
	testBeforeEncode  func(inPath string)
}

func (c compressConfig) checksumEnabled() bool { return !c.DisableCheck }

func (c compressConfig) resolvedLongWindowLog() int {
	if c.DisableLong {
		return 0
	}
	if c.LongWindowLog == 0 {
		return zstdwrap.DefaultWindowLog
	}
	return c.LongWindowLog
}

type decompressConfig struct {
	InPath            string
	OutPath           string
	Threads           int
	Jobs              int
	ErrorLogPath      string
	FailedListPath    string
	DisableFailedList bool
	Recursive         bool
	Pattern           string
	SkipExisting      bool
	WantXXHash        bool
	Stdout            io.Writer
	Stderr            io.Writer
}

type verifyConfig struct {
	InPath            string
	OrigPath          string
	Threads           int
	Jobs              int
	DisableCheck      bool
	ErrorLogPath      string
	FailedListPath    string
	DisableFailedList bool
	FailedDir         string
	DisableFailedDir  bool
	Recursive         bool
	Pattern           string
	Stdout            io.Writer
	Stderr            io.Writer
}

func (c verifyConfig) requireChecksum() bool { return !c.DisableCheck }

type batchSummary struct {
	TotalFiles               int
	Succeeded                int
	Verified                 int
	Skipped                  int
	Failed                   int
	Cancelled                int
	TotalSourceBytes         int64
	TotalRawBytes            int64
	TotalSLPKBytes           int64
	TotalCompressedBytes     int64
	TotalFallbackBytes       int64
	FilesWithFallback        int
	ErrorLogPath         string
	FailedListPath       string
	FailedDir            string
	FallbackLogPath      string
	ErrorCount           int64
	FailedFileCount      int64
	FallbackLogCount     int64
	ReproArtifacts       int
	Duration             time.Duration
}

func (s batchSummary) ok() bool { return s.Failed == 0 && s.Cancelled == 0 }

func defaultErrorLogPath(outDir string) string {
	if outDir == "" {
		return defaultErrorLogName
	}
	return filepath.Join(outDir, defaultErrorLogName)
}

func resolveTrackingPaths(
	errLogPath, failedListPath string, disableFailedList bool,
	failedDir string, disableFailedDir bool,
	fallbackDir string,
) (resolvedErrLog, resolvedFailedList, resolvedFailedDir string) {
	resolvedErrLog = errLogPath
	if resolvedErrLog == "" && fallbackDir != "" {
		resolvedErrLog = defaultErrorLogPath(fallbackDir)
	}
	baseDir := fallbackDir
	if resolvedErrLog != "" {
		baseDir = filepath.Dir(resolvedErrLog)
	}
	if !disableFailedList {
		if failedListPath != "" {
			resolvedFailedList = failedListPath
		} else if baseDir != "" {
			resolvedFailedList = filepath.Join(baseDir, defaultFailedListName)
		}
	}
	if !disableFailedDir {
		if failedDir != "" {
			resolvedFailedDir = failedDir
		} else if baseDir != "" {
			resolvedFailedDir = filepath.Join(baseDir, defaultFailedDirName)
		}
	}
	return resolvedErrLog, resolvedFailedList, resolvedFailedDir
}

func resolveFallbackLogPath(fbLogPath string, disableFBLog bool, resolvedErrLog, fallbackDir string) string {
	if disableFBLog {
		return ""
	}
	if fbLogPath != "" {
		return fbLogPath
	}
	baseDir := fallbackDir
	if resolvedErrLog != "" {
		baseDir = filepath.Dir(resolvedErrLog)
	}
	if baseDir == "" {
		return defaultFallbackLogName
	}
	return filepath.Join(baseDir, defaultFallbackLogName)
}

// shuffleTasks randomly permutes tasks in place using PCG seeded from seed
// (or a fresh cryptographic random seed when seed == 0), returning the seed used.
func shuffleTasks(tasks []fileTask, seed int64) int64 {
	if seed == 0 {
		var b [8]byte
		if _, err := crand.Read(b[:]); err == nil {
			seed = int64(binary.LittleEndian.Uint64(b[:]))
		}
		if seed == 0 {
			seed = time.Now().UnixNano()
		}
	}
	if len(tasks) <= 1 {
		return seed
	}
	u := uint64(seed)
	rng := rand.New(rand.NewPCG(u, u^0x9e3779b97f4a7c15))
	rng.Shuffle(len(tasks), func(i, j int) {
		tasks[i], tasks[j] = tasks[j], tasks[i]
	})
	return seed
}

func shortHash(h string, n int) string {
	if len(h) <= n {
		return h
	}
	return h[:n]
}

func hasTrailingPathSep(p string) bool {
	if p == "" {
		return false
	}
	last := p[len(p)-1]
	return last == '/' || last == '\\' || last == filepath.Separator
}

func jsonToSlpkZstName(name string) string {
	if strings.HasSuffix(strings.ToLower(name), ".json") {
		return name[:len(name)-len(".json")] + slpkZstExt
	}
	return name + slpkZstExt
}

func oldArchiveToSlpkZstName(name string) string {
	lower := strings.ToLower(name)
	for _, ext := range [...]string{jsonZstExt, ".json", ".zst"} {
		if strings.HasSuffix(lower, ext) {
			return name[:len(name)-len(ext)] + slpkZstExt
		}
	}
	return name + slpkZstExt
}

func slpkZstToJSONName(name string) string {
	lower := strings.ToLower(name)
	for _, ext := range [...]string{slpkZstExt, ".zst", ".slpk"} {
		if strings.HasSuffix(lower, ext) {
			return name[:len(name)-len(ext)] + ".json"
		}
	}
	return name + ".json"
}

func slpkZstToJSONZstName(name string) string {
	lower := strings.ToLower(name)
	for _, ext := range [...]string{slpkZstExt, ".zst", ".slpk"} {
		if strings.HasSuffix(lower, ext) {
			return name[:len(name)-len(ext)] + jsonZstExt
		}
	}
	return name + jsonZstExt
}

func matchPattern(pattern, name string) (bool, error) {
	if pattern == "" || pattern == "*" {
		return true, nil
	}
	if os.PathSeparator == '\\' {
		return filepath.Match(strings.ToLower(pattern), strings.ToLower(name))
	}
	return filepath.Match(pattern, name)
}

func isGeneratedArtifact(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".tmp") ||
		strings.HasSuffix(lower, ".jsonl") ||
		strings.HasSuffix(lower, slpkZstExt) ||
		strings.EqualFold(name, defaultFailedListName)
}

func discoverFiles(rootDir, pattern string, recursive, skipGenerated bool) ([]string, error) {
	var rels []string
	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == rootDir {
				return nil
			}
			if !recursive || strings.EqualFold(d.Name(), defaultFailedDirName) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if skipGenerated && isGeneratedArtifact(name) {
			return nil
		}
		matched, err := matchPattern(pattern, name)
		if err != nil {
			return fmt.Errorf("invalid pattern %q: %w", pattern, err)
		}
		if !matched {
			return nil
		}
		rel, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(rels)
	return rels, nil
}

func joinMappedRel(root, rel string, mapName func(string) string) string {
	outRel := mapName(filepath.Base(rel))
	if dir := filepath.Dir(rel); dir != "." {
		outRel = filepath.Join(dir, outRel)
	}
	return filepath.Join(root, outRel)
}

func resolveIOTasks(inPath, outPath, pattern, defaultPattern string, recursive, skipGenerated bool, mapName func(string) string) (tasks []fileTask, outRoot string, err error) {
	st, err := os.Stat(inPath)
	if err != nil {
		return nil, "", err
	}
	if !st.IsDir() {
		outFile := outPath
		if outFile == "" {
			outFile = filepath.Join(filepath.Dir(inPath), mapName(filepath.Base(inPath)))
		} else if outSt, statErr := os.Stat(outFile); (statErr == nil && outSt.IsDir()) || hasTrailingPathSep(outFile) {
			outFile = filepath.Join(outFile, mapName(filepath.Base(inPath)))
		}
		return []fileTask{{InPath: inPath, OutPath: outFile, RelPath: filepath.Base(inPath)}}, filepath.Dir(outFile), nil
	}

	outRoot = outPath
	if outRoot == "" {
		outRoot = inPath
	}
	if pattern == "" {
		pattern = defaultPattern
	}
	rels, err := discoverFiles(inPath, pattern, recursive, skipGenerated)
	if err != nil {
		return nil, outRoot, err
	}
	tasks = make([]fileTask, 0, len(rels))
	for _, rel := range rels {
		if !skipGenerated && strings.HasSuffix(strings.ToLower(rel), ".tmp") {
			continue
		}
		tasks = append(tasks, fileTask{
			InPath:  filepath.Join(inPath, rel),
			OutPath: joinMappedRel(outRoot, rel, mapName),
			RelPath: rel,
		})
	}
	return tasks, outRoot, nil
}

func resolveCompressTasks(cfg compressConfig) ([]fileTask, string, error) {
	return resolveIOTasks(cfg.InPath, cfg.OutPath, cfg.Pattern, "*.json", cfg.Recursive, true, jsonToSlpkZstName)
}

func resolveDecompressTasks(cfg decompressConfig) ([]fileTask, string, error) {
	return resolveIOTasks(cfg.InPath, cfg.OutPath, cfg.Pattern, "*"+slpkZstExt, cfg.Recursive, false, slpkZstToJSONName)
}

func resolveVerifyTasks(cfg verifyConfig) (tasks []fileTask, logDir string, err error) {
	st, err := os.Stat(cfg.InPath)
	if err != nil {
		return nil, "", err
	}
	findSidecarOrig := func(zstFile string) string {
		dir, base := filepath.Dir(zstFile), filepath.Base(zstFile)
		for _, mapFn := range [...]func(string) string{slpkZstToJSONName, slpkZstToJSONZstName} {
			cand := filepath.Join(dir, mapFn(base))
			if ost, serr := os.Stat(cand); serr == nil && !ost.IsDir() {
				return cand
			}
		}
		return ""
	}
	resolveOrigInDir := func(origRoot, rel string) string {
		candJSON := joinMappedRel(origRoot, rel, slpkZstToJSONName)
		if ost, serr := os.Stat(candJSON); serr == nil && !ost.IsDir() {
			return candJSON
		}
		candZst := joinMappedRel(origRoot, rel, slpkZstToJSONZstName)
		if ost, serr := os.Stat(candZst); serr == nil && !ost.IsDir() {
			return candZst
		}
		return candJSON
	}
	if !st.IsDir() {
		origPath := cfg.OrigPath
		if origPath != "" {
			if ost, serr := os.Stat(origPath); serr == nil && ost.IsDir() {
				origPath = resolveOrigInDir(origPath, filepath.Base(cfg.InPath))
			}
		} else {
			origPath = findSidecarOrig(cfg.InPath)
		}
		return []fileTask{{InPath: cfg.InPath, OrigPath: origPath, RelPath: filepath.Base(cfg.InPath)}}, filepath.Dir(cfg.InPath), nil
	}

	pattern := cfg.Pattern
	if pattern == "" {
		pattern = "*" + slpkZstExt
	}
	rels, err := discoverFiles(cfg.InPath, pattern, cfg.Recursive, false)
	if err != nil {
		return nil, cfg.InPath, err
	}
	tasks = make([]fileTask, 0, len(rels))
	for _, rel := range rels {
		if strings.HasSuffix(strings.ToLower(rel), ".tmp") {
			continue
		}
		inFile := filepath.Join(cfg.InPath, rel)
		origFile := ""
		if cfg.OrigPath != "" {
			origFile = resolveOrigInDir(cfg.OrigPath, rel)
		} else {
			origFile = findSidecarOrig(inFile)
		}
		tasks = append(tasks, fileTask{InPath: inFile, OrigPath: origFile, RelPath: rel})
	}
	return tasks, cfg.InPath, nil
}

func existingNonEmptyFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && st.Size() > 0
}

func defaultWriters(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	return stdout, stderr
}

func printErrorSummary(w io.Writer, summary batchSummary) {
	if summary.Failed > 0 || summary.ErrorCount > 0 {
		if summary.ErrorLogPath != "" {
			fmt.Fprintf(w, "Error Log (JSONL): %s (%d error(s) recorded)\n", summary.ErrorLogPath, summary.ErrorCount)
		}
		if summary.FailedListPath != "" && summary.FailedFileCount > 0 {
			fmt.Fprintf(w, "Failed File List:  %s (%d file(s))\n", summary.FailedListPath, summary.FailedFileCount)
		}
		if summary.FailedDir != "" && summary.ReproArtifacts > 0 {
			fmt.Fprintf(w, "Failed Repro Dir:  %s (%d artifact(s) saved)\n", summary.FailedDir, summary.ReproArtifacts)
		}
	} else {
		fmt.Fprintf(w, "Errors:           0\n")
	}
}

func runFileWorkers(ctx context.Context, tasks []fileTask, fileJobs int, onCancel func(), onTask func(idx int64, task fileTask)) {
	taskCh := make(chan fileTask, len(tasks))
	for _, t := range tasks {
		taskCh <- t
	}
	close(taskCh)

	var completed atomic.Int64
	var wg sync.WaitGroup
	for range fileJobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskCh {
				if ctx.Err() != nil {
					onCancel()
					continue
				}
				onTask(completed.Add(1), task)
			}
		}()
	}
	wg.Wait()
}

type compressFileOutcome struct {
	Task            fileTask
	Skipped         bool
	Cancelled       bool
	RawBytes        int64
	SLPKBytes       int64
	CompressedBytes int64
	NumFrames       int
	NumBlocks       uint32
	NumTxs          uint32
	FallbackBytes   int64
	OrigHash        string
	DecodedHash     string
	Verified        bool
	ReproArtifacts  int
	EncDur          time.Duration
	ZstdDur         time.Duration
	VerifyDur       time.Duration
	TotalDur        time.Duration
	Stage           ErrorStage
	Err             error
}

func processCompressFile(
	ctx context.Context,
	task fileTask,
	cfg compressConfig,
	perFileWorkers int,
	errLog *ErrorLogger,
	failedDir string,
) (out compressFileOutcome) {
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
				Command: "compress", Stage: StagePanic, InputPath: task.InPath, OutputPath: task.OutPath,
				RawBytes: out.RawBytes, SLPKBytes: out.SLPKBytes, CompressedBytes: out.CompressedBytes,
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

	logFailure := func(stage ErrorStage, err error, origHash, decHash string, decBytes int64, diff *DiffDiagnostic, failedArchivePath string) compressFileOutcome {
		out.Stage, out.Err = stage, err
		_ = errLog.Log(ErrorRecord{
			Command: "compress", Stage: stage, InputPath: task.InPath, OutputPath: task.OutPath,
			RawBytes: out.RawBytes, SLPKBytes: out.SLPKBytes, CompressedBytes: out.CompressedBytes,
			DecodedBytes: decBytes, OrigHash: origHash, DecodedHash: decHash,
			Error: err.Error(), Diff: diff, FailedArchivePath: failedArchivePath,
		})
		return out
	}

	// 1. Stat input file.
	st, err := os.Stat(task.InPath)
	if err != nil {
		return logFailure(StageStat, err, "", "", 0, nil, "")
	}
	if st.IsDir() {
		return logFailure(StageStat, fmt.Errorf("input path %s is a directory", task.InPath), "", "", 0, nil, "")
	}
	out.RawBytes = st.Size()
	if out.RawBytes == 0 {
		return logFailure(StageStat, errors.New("empty input file (0 bytes)"), "", "", 0, nil, "")
	}

	// 2. Stream XXH3-128 of original JSON (when verification is enabled).
	var origHash string
	if cfg.Verify {
		h, sz, err := hashFile(task.InPath)
		if err != nil {
			return logFailure(StageHash, err, "", "", 0, nil, "")
		}
		origHash, out.RawBytes = h, sz
		if sz == 0 {
			return logFailure(StageHash, errors.New("empty input file (0 bytes)"), "", "", 0, nil, "")
		}
	}
	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}
	if cfg.testBeforeEncode != nil {
		cfg.testBeforeEncode(task.InPath)
	}

	// 3. Stream-encode JSON -> SLPK binary.
	tEnc := time.Now()
	bin, err := solpack.EncodeFile(task.InPath, solpack.Options{Workers: perFileWorkers})
	out.EncDur = time.Since(tEnc)
	if err != nil {
		return logFailure(StageEncode, err, origHash, "", 0, nil, "")
	}
	out.SLPKBytes = int64(len(bin))

	ci, err := solpack.InspectSections(bin)
	if err != nil {
		return logFailure(StageEncode, fmt.Errorf("inspect encoded container: %w", err), origHash, "", 0, nil, "")
	}
	if err := validateZeroBlockJSON(ci); err != nil {
		return logFailure(StageEncode, err, origHash, "", 0, nil, "")
	}
	out.NumBlocks, out.NumTxs, out.FallbackBytes = ci.NumBlocks, ci.NumTxs, inspectFallbackBytes(ci)
	ci = nil

	if ctx.Err() != nil {
		bin = nil
		out.Cancelled = true
		return out
	}

	// 4 & 5. Stream-compress SLPK binary directly into <out>.tmp via CanonMF streaming,
	// avoiding any extra full compressed []byte allocation, then Flush + Sync + Close.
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

	// 6. Post-compression verification directly from .tmp on disk.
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
		out.NumFrames, out.OrigHash, out.DecodedHash, out.Verified = vr.NumFrames, origHash, vr.DecodedHash, true
	}

	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}

	// 7. Atomic rename .tmp -> final .slpk.zst ONLY after verification passes.
	if err := os.Rename(tmpPath, task.OutPath); err != nil {
		return logFailure(StageRename, err, origHash, "", 0, nil, "")
	}
	renamed = true

	// 8. Optional delete-source ONLY after verified atomic rename succeeds.
	if cfg.DeleteSource {
		if err := os.Remove(task.InPath); err != nil {
			return logFailure(StageDeleteSource, err, origHash, "", 0, nil, "")
		}
	}
	return out
}

func runBatchCompress(ctx context.Context, cfg compressConfig) batchSummary {
	tWall := time.Now()
	stdout, stderr := defaultWriters(cfg.Stdout, cfg.Stderr)

	tasks, outRoot, err := resolveCompressTasks(cfg)
	errLogPath, failedListPath, failedDir := resolveTrackingPaths(
		cfg.ErrorLogPath, cfg.FailedListPath, cfg.DisableFailedList,
		cfg.FailedDir, cfg.DisableFailedDir, outRoot,
	)
	summary := batchSummary{ErrorLogPath: errLogPath, FailedListPath: failedListPath, FailedDir: failedDir}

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

	if err != nil {
		_ = errLog.Log(ErrorRecord{Command: "compress", Stage: StageStat, InputPath: cfg.InPath, Error: err.Error()})
		fmt.Fprintf(stderr, "error: discover inputs from %s: %v\n", cfg.InPath, err)
		summary.Failed, summary.ErrorCount, summary.FailedFileCount, summary.Duration = 1, errLog.Count(), errLog.FailedFileCount(), time.Since(tWall)
		return summary
	}
	if outRoot != "" {
		if err := os.MkdirAll(outRoot, 0o755); err != nil {
			_ = errLog.Log(ErrorRecord{Command: "compress", Stage: StageWrite, InputPath: cfg.InPath, OutputPath: outRoot, Error: err.Error()})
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
		fmt.Fprintf(stderr, "[WARNING] -verify=false: post-compression xxHash (XXH3-128) verification disabled\n")
	}

	fmt.Fprintf(stdout, "=== solpack v%d Compress (libzstd %s, stream L%d %s, long=%s, check=%v) ===\n",
		solpack.FormatVersion, vStr, zstdwrap.TargetLevel, zstdwrap.TargetStrategy, longDesc, cfg.checksumEnabled())
	fmt.Fprintf(stdout, "Input:  %s (%d file(s))\n", cfg.InPath, len(tasks))
	fmt.Fprintf(stdout, "Output: %s | CPU: %d logical (auto=%d) | Threads: %d (%d jobs x %d workers/file) | Verify: %v | xxHash: %s\n",
		outRoot, numCPU, defaultThreadsForCPU(numCPU), totalThreads, fileJobs, perFileWorkers, cfg.Verify, xxhashLabel())
	fmt.Fprintf(stdout, "ErrLog: %s\n", errLogPath)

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
			res := processCompressFile(ctx, task, cfg, perFileWorkers, errLog, failedDir)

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
				ratio, pct := 0.0, 0.0
				if res.CompressedBytes > 0 {
					ratio = float64(res.RawBytes) / float64(res.CompressedBytes)
				}
				if res.RawBytes > 0 {
					pct = 100.0 * float64(res.CompressedBytes) / float64(res.RawBytes)
				}
				verStr := "xxh3=SKIP(verify=false)"
				if res.Verified {
					verStr = fmt.Sprintf("xxh3=OK(%s) verify=%v", shortHash(res.DecodedHash, 12), res.VerifyDur.Round(time.Millisecond))
				}
				fbStr := ""
				if res.FallbackBytes > 0 {
					fbStr = fmt.Sprintf(" | fallback=%d B", res.FallbackBytes)
				}
				fmt.Fprintf(stdout, "[%d/%d] OK     %s | %.2f MiB -> %.2f MiB (%.2fx, %.2f%%, %df) | %s | enc=%v zstd=%v tot=%v%s\n",
					idx, len(tasks), task.RelPath,
					mib64(res.RawBytes), mib64(res.CompressedBytes), ratio, pct, res.NumFrames,
					verStr, res.EncDur.Round(time.Millisecond), res.ZstdDur.Round(time.Millisecond),
					res.TotalDur.Round(time.Millisecond), fbStr)
			}
			printMu.Unlock()
		},
	)

	summary.Duration, summary.ErrorCount, summary.FailedFileCount = time.Since(tWall), errLog.Count(), errLog.FailedFileCount()

	fmt.Fprintf(stdout, "\n--- Compress Summary ---\n")
	fmt.Fprintf(stdout, "Files:            total=%d ok=%d skipped=%d failed=%d cancelled=%d\n",
		summary.TotalFiles, summary.Succeeded, summary.Skipped, summary.Failed, summary.Cancelled)
	if cfg.Verify {
		fmt.Fprintf(stdout, "xxHash Verified:  %d/%d\n", summary.Verified, summary.TotalFiles)
	} else {
		fmt.Fprintf(stdout, "xxHash Verified:  %d/%d (disabled via -verify=false)\n", summary.Verified, summary.TotalFiles)
	}
	if summary.TotalRawBytes > 0 && summary.TotalCompressedBytes > 0 {
		ratio := float64(summary.TotalRawBytes) / float64(summary.TotalCompressedBytes)
		pct := 100.0 * float64(summary.TotalCompressedBytes) / float64(summary.TotalRawBytes)
		rate := 0.0
		if summary.Duration.Seconds() > 0 {
			rate = mib64(summary.TotalRawBytes) / summary.Duration.Seconds()
		}
		fmt.Fprintf(stdout, "Size:             %.2f MiB (%d B) -> %.2f MiB (%d B) | ratio=%.3fx (%.2f%% raw)\n",
			mib64(summary.TotalRawBytes), summary.TotalRawBytes,
			mib64(summary.TotalCompressedBytes), summary.TotalCompressedBytes, ratio, pct)
		fmt.Fprintf(stdout, "Throughput:       %v (%.1f MiB/s raw)\n", summary.Duration.Round(time.Millisecond), rate)
	} else {
		fmt.Fprintf(stdout, "Elapsed:          %v\n", summary.Duration.Round(time.Millisecond))
	}
	if summary.TotalFallbackBytes > 0 {
		fmt.Fprintf(stdout, "Fallbacks:        %d B across %d file(s)\n", summary.TotalFallbackBytes, summary.FilesWithFallback)
	} else {
		fmt.Fprintf(stdout, "Fallbacks:        0 B\n")
	}
	printErrorSummary(stdout, summary)
	return summary
}

type decompressFileOutcome struct {
	Task            fileTask
	Skipped         bool
	Cancelled       bool
	CompressedBytes int64
	DecodedBytes    int64
	DecodedHash     string
	ZstdDur         time.Duration
	DecodeDur       time.Duration
	TotalDur        time.Duration
	Stage           ErrorStage
	Err             error
}

func decompressZstFile(path string, fileSize int64, workers int) ([]byte, error) {
	if fileSize <= parallelDecompMaxBytes {
		zstBytes, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return zstdwrap.DecompressConcatParallel(nil, zstBytes, workers)
	}
	inFile, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer inFile.Close()
	sr, err := zstdwrap.NewStreamReader(bufio.NewReaderSize(inFile, 1<<20))
	if err != nil {
		return nil, err
	}
	bin, readErr := io.ReadAll(sr)
	closeErr := sr.Close()
	if readErr != nil {
		return nil, readErr
	}
	return bin, closeErr
}

func processDecompressFile(
	ctx context.Context,
	task fileTask,
	cfg decompressConfig,
	perFileWorkers int,
	errLog *ErrorLogger,
) (out decompressFileOutcome) {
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
				Command: "decompress", Stage: StagePanic, InputPath: task.InPath, OutputPath: task.OutPath,
				CompressedBytes: out.CompressedBytes, DecodedBytes: out.DecodedBytes,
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

	logFailure := func(stage ErrorStage, err error) decompressFileOutcome {
		out.Stage, out.Err = stage, err
		_ = errLog.Log(ErrorRecord{
			Command: "decompress", Stage: stage, InputPath: task.InPath, OutputPath: task.OutPath,
			CompressedBytes: out.CompressedBytes, DecodedBytes: out.DecodedBytes, DecodedHash: out.DecodedHash,
			Error: err.Error(),
		})
		return out
	}

	st, err := os.Stat(task.InPath)
	if err != nil {
		return logFailure(StageStat, err)
	}
	if st.IsDir() {
		return logFailure(StageStat, fmt.Errorf("input path %s is a directory", task.InPath))
	}
	out.CompressedBytes = st.Size()
	if out.CompressedBytes == 0 {
		return logFailure(StageZstdDecompress, fmt.Errorf("compressed file %s is empty", task.InPath))
	}

	tZ := time.Now()
	bin, zErr := decompressZstFile(task.InPath, out.CompressedBytes, perFileWorkers)
	out.ZstdDur = time.Since(tZ)
	if zErr != nil {
		return logFailure(StageZstdDecompress, zErr)
	}
	if ctx.Err() != nil {
		bin = nil
		out.Cancelled = true
		return out
	}

	if err := os.MkdirAll(filepath.Dir(tmpPath), 0o755); err != nil {
		return logFailure(StageWrite, err)
	}
	outFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return logFailure(StageWrite, err)
	}
	bw := bufio.NewWriterSize(outFile, 4<<20)
	var dst io.Writer = bw
	var hashSum func() string
	if cfg.WantXXHash {
		hasher := newVerifyHasher()
		dst = io.MultiWriter(bw, hasher)
		hashSum = func() string { return formatXXH3(hasher.Sum128()) }
	}
	cw := &countingWriter{w: dst}

	tDec := time.Now()
	decErr := solpack.DecodeToWriter(bin, cw, solpack.Options{Workers: perFileWorkers})
	bin = nil
	if decErr == nil {
		decErr = bw.Flush()
	}
	if decErr == nil {
		decErr = outFile.Sync()
	}
	closeErr := outFile.Close()
	out.DecodeDur, out.DecodedBytes = time.Since(tDec), cw.n
	if decErr != nil {
		return logFailure(StageDecode, decErr)
	}
	if closeErr != nil {
		return logFailure(StageWrite, closeErr)
	}
	if hashSum != nil {
		out.DecodedHash = hashSum()
	}
	if ctx.Err() != nil {
		out.Cancelled = true
		return out
	}
	if err := os.Rename(tmpPath, task.OutPath); err != nil {
		return logFailure(StageRename, err)
	}
	renamed = true
	return out
}

func runBatchDecompress(ctx context.Context, cfg decompressConfig) batchSummary {
	tWall := time.Now()
	stdout, stderr := defaultWriters(cfg.Stdout, cfg.Stderr)

	tasks, outRoot, err := resolveDecompressTasks(cfg)
	errLogPath, failedListPath, _ := resolveTrackingPaths(
		cfg.ErrorLogPath, cfg.FailedListPath, cfg.DisableFailedList, "", true, outRoot,
	)
	summary := batchSummary{ErrorLogPath: errLogPath, FailedListPath: failedListPath}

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

	if err != nil {
		_ = errLog.Log(ErrorRecord{Command: "decompress", Stage: StageStat, InputPath: cfg.InPath, Error: err.Error()})
		fmt.Fprintf(stderr, "error: discover inputs from %s: %v\n", cfg.InPath, err)
		summary.Failed, summary.ErrorCount, summary.FailedFileCount, summary.Duration = 1, errLog.Count(), errLog.FailedFileCount(), time.Since(tWall)
		return summary
	}

	totalThreads, fileJobs, perFileWorkers := resolveThreadPlan(cfg.Threads, cfg.Jobs, len(tasks))
	numCPU := runtime.NumCPU()
	fmt.Fprintf(stdout, "=== solpack v%d Decompress (parallel/streaming zstd, windowLogMax=%d) ===\n",
		solpack.FormatVersion, zstdwrap.MaxDecodeWindowLog)
	fmt.Fprintf(stdout, "Input:  %s (%d file(s))\n", cfg.InPath, len(tasks))
	fmt.Fprintf(stdout, "Output: %s | CPU: %d logical (auto=%d) | Threads: %d (%d jobs x %d workers/file) | xxHash: %s\n",
		outRoot, numCPU, defaultThreadsForCPU(numCPU), totalThreads, fileJobs, perFileWorkers, xxhashLabel())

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
			res := processDecompressFile(ctx, task, cfg, perFileWorkers, errLog)

			sumMu.Lock()
			switch {
			case res.Cancelled:
				summary.Cancelled++
			case res.Skipped:
				summary.Skipped++
			case res.Err != nil:
				summary.Failed++
			default:
				summary.Succeeded++
				summary.TotalCompressedBytes += res.CompressedBytes
				summary.TotalRawBytes += res.DecodedBytes
			}
			sumMu.Unlock()

			printMu.Lock()
			switch {
			case res.Cancelled:
				fmt.Fprintf(stdout, "[%d/%d] CANCEL %s\n", idx, len(tasks), task.RelPath)
			case res.Skipped:
				fmt.Fprintf(stdout, "[%d/%d] SKIP   %s (output exists)\n", idx, len(tasks), task.RelPath)
			case res.Err != nil:
				fmt.Fprintf(stdout, "[%d/%d] FAIL   %s [stage=%s]: %v\n", idx, len(tasks), task.RelPath, res.Stage, res.Err)
			default:
				hashPart := ""
				if res.DecodedHash != "" {
					hashPart = " | xxh3=" + res.DecodedHash
				}
				fmt.Fprintf(stdout, "[%d/%d] OK     %s | %.2f MiB -> %.2f MiB | zstd=%v decode=%v tot=%v%s\n",
					idx, len(tasks), task.RelPath,
					mib64(res.CompressedBytes), mib64(res.DecodedBytes),
					res.ZstdDur.Round(time.Millisecond), res.DecodeDur.Round(time.Millisecond),
					res.TotalDur.Round(time.Millisecond), hashPart)
			}
			printMu.Unlock()
		},
	)

	summary.Duration, summary.ErrorCount, summary.FailedFileCount = time.Since(tWall), errLog.Count(), errLog.FailedFileCount()

	fmt.Fprintf(stdout, "\n--- Decompress Summary ---\n")
	fmt.Fprintf(stdout, "Files:            total=%d ok=%d skipped=%d failed=%d cancelled=%d\n",
		summary.TotalFiles, summary.Succeeded, summary.Skipped, summary.Failed, summary.Cancelled)
	if summary.TotalRawBytes > 0 && summary.Duration.Seconds() > 0 {
		fmt.Fprintf(stdout, "Output:           %.2f MiB (%d B) in %v (%.1f MiB/s raw)\n",
			mib64(summary.TotalRawBytes), summary.TotalRawBytes,
			summary.Duration.Round(time.Millisecond), mib64(summary.TotalRawBytes)/summary.Duration.Seconds())
	} else {
		fmt.Fprintf(stdout, "Elapsed:          %v\n", summary.Duration.Round(time.Millisecond))
	}
	printErrorSummary(stdout, summary)
	return summary
}

func runBatchVerify(ctx context.Context, cfg verifyConfig) batchSummary {
	tWall := time.Now()
	stdout, stderr := defaultWriters(cfg.Stdout, cfg.Stderr)

	tasks, logDir, err := resolveVerifyTasks(cfg)
	errLogPath, failedListPath, failedDir := resolveTrackingPaths(
		cfg.ErrorLogPath, cfg.FailedListPath, cfg.DisableFailedList,
		cfg.FailedDir, cfg.DisableFailedDir, logDir,
	)
	summary := batchSummary{ErrorLogPath: errLogPath, FailedListPath: failedListPath, FailedDir: failedDir}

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

	if err != nil {
		_ = errLog.Log(ErrorRecord{Command: "verify", Stage: StageStat, InputPath: cfg.InPath, Error: err.Error()})
		fmt.Fprintf(stderr, "error: discover verify inputs from %s: %v\n", cfg.InPath, err)
		summary.Failed, summary.ErrorCount, summary.FailedFileCount, summary.Duration = 1, errLog.Count(), errLog.FailedFileCount(), time.Since(tWall)
		return summary
	}

	totalThreads, fileJobs, perFileWorkers := resolveThreadPlan(cfg.Threads, cfg.Jobs, len(tasks))
	numCPU := runtime.NumCPU()
	reqCheck := cfg.requireChecksum()
	fmt.Fprintf(stdout, "=== solpack v%d Verify (require-check=%v, windowLogMax=%d) ===\n",
		solpack.FormatVersion, reqCheck, zstdwrap.MaxDecodeWindowLog)
	fmt.Fprintf(stdout, "Input:  %s (%d file(s))\n", cfg.InPath, len(tasks))
	if cfg.OrigPath != "" {
		fmt.Fprintf(stdout, "Orig:   %s\n", cfg.OrigPath)
	}
	fmt.Fprintf(stdout, "CPU: %d logical (auto=%d) | Threads: %d (%d jobs x %d workers/file) | xxHash: %s | ErrLog: %s\n",
		numCPU, defaultThreadsForCPU(numCPU), totalThreads, fileJobs, perFileWorkers, xxhashLabel(), errLogPath)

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
			t0 := time.Now()
			vr := runVerifyTaskWithRecover(task, perFileWorkers, reqCheck, errLog, failedDir)
			dur := time.Since(t0)

			sumMu.Lock()
			if vr.Err != nil {
				summary.Failed++
				if vr.Diff != nil {
					if vr.Diff.ReproExpectedPath != "" {
						summary.ReproArtifacts++
					}
					if vr.Diff.ReproActualPath != "" {
						summary.ReproArtifacts++
					}
				}
			} else {
				summary.Succeeded++
				if vr.ComparedOrig {
					summary.Verified++
				}
				summary.TotalCompressedBytes += vr.CompressedBytes
				summary.TotalRawBytes += vr.DecodedBytes
				if vr.FallbackBytes > 0 {
					summary.TotalFallbackBytes += vr.FallbackBytes
					summary.FilesWithFallback++
				}
			}
			sumMu.Unlock()

			printMu.Lock()
			if vr.Err != nil {
				fmt.Fprintf(stdout, "[%d/%d] FAIL   %s [stage=%s]: %v\n", idx, len(tasks), task.RelPath, vr.Stage, vr.Err)
			} else {
				mode, hashField := "integrity-only", "xxh3="+shortHash(vr.DecodedHash, 12)
				if vr.ComparedOrig {
					mode, hashField = "byte-exact", fmt.Sprintf("xxh3=OK(%s)", shortHash(vr.DecodedHash, 12))
				}
				fbStr := ""
				if vr.FallbackBytes > 0 {
					fbStr = fmt.Sprintf(" | fallback=%d B", vr.FallbackBytes)
				}
				fmt.Fprintf(stdout, "[%d/%d] OK     %s | %s | %.2f MiB -> %.2f MiB | %s | tot=%v%s\n",
					idx, len(tasks), task.RelPath, mode,
					mib64(vr.CompressedBytes), mib64(vr.DecodedBytes),
					hashField, dur.Round(time.Millisecond), fbStr)
			}
			printMu.Unlock()
		},
	)

	summary.Duration, summary.ErrorCount, summary.FailedFileCount = time.Since(tWall), errLog.Count(), errLog.FailedFileCount()

	fmt.Fprintf(stdout, "\n--- Verify Summary ---\n")
	fmt.Fprintf(stdout, "Files:            total=%d ok=%d failed=%d cancelled=%d\n",
		summary.TotalFiles, summary.Succeeded, summary.Failed, summary.Cancelled)
	if summary.Succeeded > summary.Verified {
		fmt.Fprintf(stdout, "xxHash Verified:  %d/%d (%d integrity-only)\n",
			summary.Verified, summary.TotalFiles, summary.Succeeded-summary.Verified)
	} else {
		fmt.Fprintf(stdout, "xxHash Verified:  %d/%d\n", summary.Verified, summary.TotalFiles)
	}
	fmt.Fprintf(stdout, "Elapsed:          %v\n", summary.Duration.Round(time.Millisecond))
	if summary.TotalFallbackBytes > 0 {
		fmt.Fprintf(stdout, "Fallbacks:        %d B across %d file(s)\n", summary.TotalFallbackBytes, summary.FilesWithFallback)
	}
	printErrorSummary(stdout, summary)
	return summary
}

func runVerifyTaskWithRecover(task fileTask, workers int, requireChecksum bool, errLog *ErrorLogger, failedDir string) (vr verifyResult) {
	defer func() {
		if r := recover(); r != nil {
			vr.Stage, vr.Err = StagePanic, fmt.Errorf("panic: %v", r)
			_ = errLog.Log(ErrorRecord{
				Command: "verify", Stage: StagePanic, InputPath: task.InPath, OutputPath: task.OrigPath,
				Error: vr.Err.Error(), StackTrace: string(debug.Stack()),
			})
		}
	}()

	vr = verifyCompressedFile(task.InPath, task.OrigPath, "", 0, workers, requireChecksum, failedDir, task.RelPath)
	if vr.Err != nil {
		_ = errLog.Log(ErrorRecord{
			Command: "verify", Stage: vr.Stage, InputPath: task.InPath, OutputPath: task.OrigPath,
			RawBytes: vr.OrigBytes, SLPKBytes: vr.SLPKBytes, CompressedBytes: vr.CompressedBytes,
			DecodedBytes: vr.DecodedBytes, OrigHash: vr.OrigHash, DecodedHash: vr.DecodedHash,
			Error: vr.Err.Error(), Diff: vr.Diff,
		})
	}
	return vr
}

func mib64(b int64) float64 { return float64(b) / (1024 * 1024) }
