package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultErrorLogName    = "solpack_errors.jsonl"
	defaultFailedListName  = "solpack_failed_files.txt"
	defaultFailedDirName   = "failed_cases"
	defaultFallbackLogName = "solpack_fallbacks.jsonl"
)

// ErrorStage identifies the exact pipeline stage where a file failed.
type ErrorStage string

const (
	StageStat           ErrorStage = "stat"
	StageSourceZstd     ErrorStage = "source_zstd_decompress"
	StageHash           ErrorStage = "hash"
	StageEncode         ErrorStage = "encode"
	StageZstdCompress   ErrorStage = "zstd_compress"
	StageWrite          ErrorStage = "write"
	StageZstdDecompress ErrorStage = "zstd_decompress"
	StageZstdNewReader  ErrorStage = "zstd_newreader"
	StageDecode         ErrorStage = "decode"
	StageVerifyMismatch ErrorStage = "verify_mismatch"
	StageRename         ErrorStage = "rename"
	StageDeleteSource   ErrorStage = "delete_source"
	StagePanic          ErrorStage = "panic"
)

// shouldPreserveFailedArchive returns true for post-compression verification,
// decoding, or zstd decompression failures where keeping the generated .slpk.zst
// archive helps reproduce codec/zstd bugs offline (never for corrupt input JSON).
func shouldPreserveFailedArchive(stage ErrorStage) bool {
	switch stage {
	case StageVerifyMismatch, StageDecode, StageZstdDecompress, StageZstdNewReader:
		return true
	default:
		return false
	}
}

// DiffDiagnostic captures streaming byte-diff and semantic JSON comparison
// details when post-compression or standalone verification detects a mismatch.
type DiffDiagnostic struct {
	FirstDiffOffset       int64  `json:"first_diff_offset"`
	LineNumber            int64  `json:"line_number"`
	BlockIndex            int    `json:"block_index"`
	ExpectedLen           int64  `json:"expected_len"`
	ActualLen             int64  `json:"actual_len"`
	ExpectedSnippet       string `json:"expected_snippet"`
	ActualSnippet         string `json:"actual_snippet"`
	JSONSemanticallyEqual *bool  `json:"json_semantically_equal,omitempty"`
	SemanticNote          string `json:"semantic_note,omitempty"`
	ReproExpectedPath     string `json:"repro_expected_path,omitempty"`
	ReproActualPath       string `json:"repro_actual_path,omitempty"`
}

// ErrorRecord is a single JSON Lines entry persisted to the error tracking log.
type ErrorRecord struct {
	Timestamp             string          `json:"timestamp"`
	Command               string          `json:"command"`
	Stage                 ErrorStage      `json:"stage"`
	InputPath             string          `json:"input_path"`
	OutputPath            string          `json:"output_path,omitempty"`
	SourceCompressedBytes int64           `json:"source_compressed_bytes,omitempty"`
	RawBytes              int64           `json:"raw_bytes,omitempty"`
	SLPKBytes             int64           `json:"slpk_bytes,omitempty"`
	CompressedBytes       int64           `json:"compressed_bytes,omitempty"`
	DecodedBytes          int64           `json:"decoded_bytes,omitempty"`
	HashAlgo              string          `json:"hash_algo,omitempty"`
	OrigHash              string          `json:"orig_hash,omitempty"`
	DecodedHash           string          `json:"decoded_hash,omitempty"`
	Error                 string          `json:"error"`
	StackTrace            string          `json:"stack_trace,omitempty"`
	Diff                  *DiffDiagnostic `json:"diff,omitempty"`
	FailedArchivePath     string          `json:"failed_archive_path,omitempty"`
}

// FallbackSample captures a compact preview and classification of an individual
// raw fallback entry inside SecFraming for offline codec research.
type FallbackSample struct {
	Kind      string   `json:"kind"` // "block", "tx", or "aux"
	Bytes     int      `json:"bytes"`
	ExtraKeys []string `json:"extra_keys,omitempty"`
	Head      string   `json:"head"`
	Tail      string   `json:"tail,omitempty"`
}

// FallbackRecord is a single JSON Lines entry persisted to solpack_fallbacks.jsonl
// whenever a successfully encoded/converted file contains raw fallback bytes.
type FallbackRecord struct {
	Timestamp             string           `json:"timestamp"`
	Command               string           `json:"command"`
	InputPath             string           `json:"input_path"`
	OutputPath            string           `json:"output_path,omitempty"`
	SourceCompressedBytes int64            `json:"source_compressed_bytes,omitempty"`
	RawBytes              int64            `json:"raw_bytes,omitempty"`
	CompressedBytes       int64            `json:"compressed_bytes,omitempty"`
	NumBlocks             uint32           `json:"num_blocks,omitempty"`
	NumTxs                uint32           `json:"num_txs,omitempty"`
	FallbackBytes         int64            `json:"fallback_bytes"`
	FallbackPct           float64          `json:"fallback_pct,omitempty"`
	FallbackItems         int              `json:"fallback_items"`
	BlockFallbacks        int              `json:"block_fallbacks,omitempty"`
	TxFallbacks           int              `json:"tx_fallbacks,omitempty"`
	AuxFallbacks          int              `json:"aux_fallbacks,omitempty"`
	Samples               []FallbackSample `json:"samples,omitempty"`
}

// FallbackLogger writes JSON Lines fallback diagnostics with mutex synchronization
// and immediate fsync durability. The file is created lazily on the first fallback.
type FallbackLogger struct {
	path  string
	mu    sync.Mutex
	f     *os.File
	count atomic.Int64
}

func NewFallbackLogger(path string) *FallbackLogger {
	return &FallbackLogger{path: path}
}

func (l *FallbackLogger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *FallbackLogger) Count() int64 {
	if l == nil {
		return 0
	}
	return l.count.Load()
}

func (l *FallbackLogger) Log(rec FallbackRecord) error {
	if l == nil || l.path == "" {
		return nil
	}
	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal fallback record: %w", err)
	}
	line = append(line, '\n')

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := appendSyncFile(l.path, "fallback log", &l.f, line); err != nil {
		return err
	}
	l.count.Add(1)
	return nil
}

func (l *FallbackLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return syncCloseFile(&l.f)
}

// ErrorLogger writes JSON Lines error records (and an optional companion
// newline-delimited failed-file list) to disk with mutex synchronization and
// immediate fsync durability on every error. Both files are created lazily on
// the first logged error so clean runs leave zero extra files.
type ErrorLogger struct {
	path           string
	failedListPath string
	mu             sync.Mutex
	f              *os.File
	failedFile     *os.File
	failedSeen     map[string]struct{}
	count          atomic.Int64
	failedCount    atomic.Int64
}

func NewErrorLogger(path string) (*ErrorLogger, error) {
	return NewErrorLoggerWithFailedList(path, "")
}

func NewErrorLoggerWithFailedList(logPath, failedListPath string) (*ErrorLogger, error) {
	return &ErrorLogger{
		path:           logPath,
		failedListPath: failedListPath,
		failedSeen:     make(map[string]struct{}),
	}, nil
}

func (l *ErrorLogger) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *ErrorLogger) FailedListPath() string {
	if l == nil {
		return ""
	}
	return l.failedListPath
}

func (l *ErrorLogger) Count() int64 {
	if l == nil {
		return 0
	}
	return l.count.Load()
}

func (l *ErrorLogger) FailedFileCount() int64 {
	if l == nil {
		return 0
	}
	return l.failedCount.Load()
}

func appendSyncFile(path, label string, fp **os.File, data []byte) error {
	if *fp == nil {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("create %s dir %s: %w", label, dir, err)
			}
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return fmt.Errorf("open %s %s: %w", label, path, err)
		}
		*fp = f
	}
	if _, err := (*fp).Write(data); err != nil {
		return fmt.Errorf("write %s %s: %w", label, path, err)
	}
	if err := (*fp).Sync(); err != nil {
		return fmt.Errorf("sync %s %s: %w", label, path, err)
	}
	return nil
}

func syncCloseFile(fp **os.File) error {
	if *fp == nil {
		return nil
	}
	syncErr := (*fp).Sync()
	closeErr := (*fp).Close()
	*fp = nil
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// Log appends rec as a single JSON line and records rec.InputPath into the
// companion failed-file list (deduplicated per run), calling Sync() immediately.
func (l *ErrorLogger) Log(rec ErrorRecord) error {
	if l == nil || (l.path == "" && l.failedListPath == "") {
		return nil
	}
	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if rec.HashAlgo == "" && (rec.OrigHash != "" || rec.DecodedHash != "") {
		rec.HashAlgo = verifyHashAlgo
	}

	var line []byte
	if l.path != "" {
		var err error
		if line, err = json.Marshal(rec); err != nil {
			return fmt.Errorf("marshal error record: %w", err)
		}
		line = append(line, '\n')
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	var firstErr error
	if l.path != "" {
		if err := appendSyncFile(l.path, "error log", &l.f, line); err != nil {
			firstErr = err
		} else {
			l.count.Add(1)
		}
	}
	if l.failedListPath != "" && rec.InputPath != "" {
		if _, dup := l.failedSeen[rec.InputPath]; !dup {
			if err := appendSyncFile(l.failedListPath, "failed list", &l.failedFile, []byte(rec.InputPath+"\n")); err != nil {
				if firstErr == nil {
					firstErr = err
				}
			} else {
				l.failedSeen[rec.InputPath] = struct{}{}
				l.failedCount.Add(1)
			}
		}
	}
	return firstErr
}

// Close flushes and closes the underlying error log and failed-file list if opened.
func (l *ErrorLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	err1 := syncCloseFile(&l.f)
	err2 := syncCloseFile(&l.failedFile)
	if err1 != nil {
		return err1
	}
	return err2
}

// sanitizeReproBase constructs a safe, collision-resistant filename prefix for
// reproducer artifacts in failed_cases/. Nested relative paths include an 8-hex
// XXH3-128 suffix so identical basenames from different subdirectories never collide.
func sanitizeReproBase(relPath, inputPath string) string {
	src := relPath
	if src == "" {
		src = filepath.Base(inputPath)
	}
	base := filepath.Base(src)
	lower := strings.ToLower(base)
	for _, ext := range [...]string{slpkZstExt, jsonZstExt, ".json", ".zst", ".slpk"} {
		if strings.HasSuffix(lower, ext) {
			base = base[:len(base)-len(ext)]
			break
		}
	}

	var sb strings.Builder
	sb.Grow(len(base))
	for i := 0; i < len(base); i++ {
		c := base[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('_')
		}
	}
	sanitized := strings.Trim(sb.String(), "._")
	if len(sanitized) > 80 {
		sanitized = strings.TrimRight(sanitized[:80], "._")
	}
	if sanitized == "" {
		sanitized = "case"
	}

	if relPath != "" {
		if dir := filepath.Dir(relPath); dir != "." && dir != "" {
			sum := hashBytesXXH3([]byte(filepath.ToSlash(relPath)))
			sanitized += "_" + hex.EncodeToString(sum[:4])
		}
	}
	return sanitized
}

func numberedPrefix(prefix string, attempt int) string {
	if attempt <= 1 {
		return prefix
	}
	return fmt.Sprintf("%s_%d", prefix, attempt)
}

func writeSyncClose(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeReproBlockPair lazily creates failedDir and atomically writes the
// expected and actual JSON reproducer blocks using O_CREATE|O_EXCL.
func writeReproBlockPair(failedDir, relPath, inputPath, blockTag string, expected, actual []byte) (expPath, actPath string, err error) {
	if failedDir == "" {
		return "", "", nil
	}
	if err := os.MkdirAll(failedDir, 0o755); err != nil {
		return "", "", fmt.Errorf("create failed repro dir %s: %w", failedDir, err)
	}
	prefix := sanitizeReproBase(relPath, inputPath)
	if blockTag == "" {
		blockTag = "framing"
	}

	for attempt := 1; attempt <= 10000; attempt++ {
		np := numberedPrefix(prefix, attempt)
		expCand := filepath.Join(failedDir, fmt.Sprintf("%s.%s.expected.json", np, blockTag))
		actCand := filepath.Join(failedDir, fmt.Sprintf("%s.%s.actual.json", np, blockTag))

		expF, err := os.OpenFile(expCand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", "", fmt.Errorf("create expected repro %s: %w", expCand, err)
		}
		actF, err := os.OpenFile(actCand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			_ = expF.Close()
			_ = os.Remove(expCand)
			if os.IsExist(err) {
				continue
			}
			return "", "", fmt.Errorf("create actual repro %s: %w", actCand, err)
		}
		if err := writeSyncClose(expF, expected); err != nil {
			_ = actF.Close()
			_ = os.Remove(expCand)
			_ = os.Remove(actCand)
			return "", "", fmt.Errorf("write expected repro %s: %w", expCand, err)
		}
		if err := writeSyncClose(actF, actual); err != nil {
			_ = os.Remove(expCand)
			_ = os.Remove(actCand)
			return "", "", fmt.Errorf("write actual repro %s: %w", actCand, err)
		}
		return expCand, actCand, nil
	}
	return "", "", fmt.Errorf("exhausted unique filenames in %s for %s.%s", failedDir, prefix, blockTag)
}

// preserveFailedArchive lazily creates failedDir and saves the temporary
// .slpk.zst archive as <failedDir>/<sanitizedBase>.failed.slpk.zst, then removes srcPath.
func preserveFailedArchive(srcPath, failedDir, relPath, inputPath string) (string, error) {
	if failedDir == "" || srcPath == "" {
		return "", nil
	}
	srcF, err := os.Open(srcPath)
	if err != nil {
		return "", fmt.Errorf("open failed archive %s: %w", srcPath, err)
	}
	defer srcF.Close()

	if err := os.MkdirAll(failedDir, 0o755); err != nil {
		return "", fmt.Errorf("create failed repro dir %s: %w", failedDir, err)
	}
	prefix := sanitizeReproBase(relPath, inputPath)

	for attempt := 1; attempt <= 10000; attempt++ {
		dstCand := filepath.Join(failedDir, fmt.Sprintf("%s.failed%s", numberedPrefix(prefix, attempt), slpkZstExt))
		dstF, err := os.OpenFile(dstCand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", fmt.Errorf("create preserved archive %s: %w", dstCand, err)
		}
		_, copyErr := io.Copy(dstF, srcF)
		var syncErr error
		if copyErr == nil {
			syncErr = dstF.Sync()
		}
		closeErr := dstF.Close()
		if copyErr != nil || syncErr != nil || closeErr != nil {
			_ = os.Remove(dstCand)
			if copyErr != nil {
				return "", fmt.Errorf("copy failed archive to %s: %w", dstCand, copyErr)
			}
			if syncErr != nil {
				return "", fmt.Errorf("sync failed archive %s: %w", dstCand, syncErr)
			}
			return "", fmt.Errorf("close failed archive %s: %w", dstCand, closeErr)
		}
		_ = srcF.Close()
		_ = os.Remove(srcPath)
		return dstCand, nil
	}
	return "", fmt.Errorf("exhausted unique archive filenames in %s for %s", failedDir, prefix)
}
