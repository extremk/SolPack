package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

const baselineLazy15STBytes = 163044065

func usage(w io.Writer) {
	numCPU := runtime.NumCPU()
	autoT := defaultThreadsForCPU(numCPU)
	maxT := maxBatchThreadsForCPU(numCPU)
	fmt.Fprintf(w, `solpack — 100%% 字节级无损 Solana jsonParsed 区块压缩与格式转换工具 (v%d, 流式 zstd L%d %s, --long=%d --check)

检测到 CPU: %d 个逻辑核心 -> 自动默认 -threads=%d（逻辑核心数的一半；上限 %d）

用法:
  格式转换（旧版 .json.zst -> 新版 .slpk.zst，流式无临时 JSON，默认随机打乱顺序与严格 XXH3-128 校验）:
    solpack convert    -in <旧版目录|文件> [-out <目标目录|文件>] [-threads %d] [-jobs 0] [-shuffle=true] [-seed 0]
                       [-long %d] [-check=true] [-verify=true] [-error-log <路径>] [-failed-list <路径>]
                       [-failed-dir <目录>] [-fallback-log <路径>] [-recursive=true] [-pattern "*.json.zst"]
                       [-skip-existing=true] [-delete-source=false]

  直接压缩（默认模式）:
    solpack -in <目录|文件> [-out <目录|文件>] [-threads %d] [-jobs 0] [-long %d] [-check=true] [-verify=true]
            [-error-log <路径>] [-failed-list <路径>] [-failed-dir <目录>] [-recursive=true] [-pattern "*.json"]
            [-skip-existing=true] [-delete-source=false]

  子命令:
    solpack convert    -in <旧版目录|文件> [-out <目标目录|文件>] [-threads %d] [-jobs 0] [-long %d] [-check=true] [-verify=true]
                       [-error-log <路径>] [-failed-list <路径>] [-failed-dir <目录>] [-recursive=true] [-pattern "*.json.zst"]
                       [-skip-existing=true] [-delete-source=false]
    solpack compress   -in <目录|文件> [-out <目录|文件>] [-threads %d] [-jobs 0] [-long %d] [-check=true] [-verify=true]
                       [-error-log <路径>] [-failed-list <路径>] [-failed-dir <目录>] [-recursive=true] [-pattern "*.json"]
                       [-skip-existing=true] [-delete-source=false]
    solpack decompress -in <目录|文件> [-out <目录|文件>] [-threads %d] [-jobs 0]
                       [-error-log <路径>] [-failed-list <路径>] [-recursive=true] [-pattern "*.slpk.zst"]
                       [-skip-existing=true] [-xxhash=false]
    solpack verify     -in <目录|文件> [-orig <目录|文件>] [-threads %d] [-jobs 0] [-check=true]
                       [-error-log <路径>] [-failed-list <路径>] [-failed-dir <目录>] [-recursive=true] [-pattern "*.slpk.zst"]
    solpack bench      -file <json文件> [-workers %d] [-long %d] [-check=true] [-sections=true]
    solpack version

  常用选项:
    -in 路径            输入文件或目录（必填）
    -out 路径           输出文件或目录（默认保存在输入同目录）
    -threads N          总工作线程数（默认 %d = %d 个逻辑核心的一半，上限 %d）
    -jobs N             并发处理的文件数（默认 0 = 按内存安全策略自动分配）
    -recursive          递归检查子目录（默认 true；传 -recursive=false 仅扫描顶层目录）
    -skip-existing      跳过已存在的输出文件（默认 true；传 -skip-existing=false 强制覆盖）
    -long W             Zstd 长距离匹配窗口 windowLog（默认 %d = 8 MiB；0 表示禁用；有效范围 10..31）
    -check              写入/校验 Zstd XXH64 帧完整性校验和（默认 true）
    -verify             压缩/转换后自动解压并逐字节比对 xxHash (XXH3-128)（默认 true）
    -delete-source      验证通过并原子落盘后删除源文件（默认 false）
    -error-log 路径     JSONL 错误日志路径（默认 <输出目录>/solpack_errors.jsonl；仅出错时创建）
    -failed-list 路径   失败输入文件清单路径（默认 <日志目录>/solpack_failed_files.txt；传 "" 禁用）
    -failed-dir 目录    失败区块复现 JSON 与失败归档保存目录（默认 <日志目录>/failed_cases；传 "" 禁用）

  命令别名:
    repack -> convert
    encode -> compress
    decode -> decompress

  查看子命令帮助:
    solpack <子命令> -h    或    solpack help <子命令>
`, solpack.FormatVersion, zstdwrap.TargetLevel, zstdwrap.TargetStrategy, zstdwrap.DefaultWindowLog,
		numCPU, autoT, maxT,
		autoT, zstdwrap.DefaultWindowLog,
		autoT, zstdwrap.DefaultWindowLog,
		autoT, zstdwrap.DefaultWindowLog,
		autoT, zstdwrap.DefaultWindowLog,
		autoT,
		autoT,
		autoT, zstdwrap.DefaultWindowLog,
		autoT, numCPU, maxT,
		zstdwrap.DefaultWindowLog)
}

func setChineseFlagUsage(fs *flag.FlagSet, synopsis, desc string) {
	fs.Usage = func() {
		w := fs.Output()
		fmt.Fprintf(w, "用法: %s\n", synopsis)
		if desc != "" {
			fmt.Fprintf(w, "说明: %s\n", desc)
		}
		hasFlags := false
		fs.VisitAll(func(*flag.Flag) { hasFlags = true })
		if !hasFlags {
			return
		}
		fmt.Fprintln(w, "\n选项:")
		fs.VisitAll(func(f *flag.Flag) {
			typeName, usageStr := flag.UnquoteUsage(f)
			if typeName != "" && strings.HasPrefix(f.Usage, "`"+typeName+"` ") {
				usageStr = strings.TrimPrefix(usageStr, typeName+" ")
			}
			isString := false
			if g, ok := f.Value.(flag.Getter); ok {
				_, isString = g.Get().(string)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "  -%s", f.Name)
			if typeName != "" {
				b.WriteString(" " + typeName)
			}
			b.WriteString("\n        ")
			b.WriteString(strings.ReplaceAll(usageStr, "\n", "\n        "))
			if f.DefValue != "" {
				if isString {
					fmt.Fprintf(&b, "（默认 %q）", f.DefValue)
				} else {
					fmt.Fprintf(&b, "（默认 %s）", f.DefValue)
				}
			}
			fmt.Fprintln(w, b.String())
		})
	}
}

func visitedFlagMap(fs *flag.FlagSet) map[string]bool {
	m := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { m[f.Name] = true })
	return m
}

func validateLongWindowLog(longLog int, stderr io.Writer) bool {
	if longLog != 0 && (longLog < zstdwrap.MinWindowLog || longLog > zstdwrap.MaxWindowLog) {
		fmt.Fprintf(stderr, "错误: -long 必须为 0（禁用）或介于 %d 和 %d 之间（当前值 %d）\n",
			zstdwrap.MinWindowLog, zstdwrap.MaxWindowLog, longLog)
		return false
	}
	return true
}

func defaultWorkers() int { return min(defaultThreads(), solpack.MaxWorkers) }

func clampWorkers(w int) int {
	if w <= 0 {
		return defaultWorkers()
	}
	return min(w, solpack.MaxWorkers)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if code := runCLI(ctx, os.Args[1:], os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

func runCLI(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 1
	}

	first := args[0]
	switch first {
	case "-h", "--help":
		usage(stdout)
		return 0
	case "help":
		if len(args) == 1 {
			usage(stdout)
			return 0
		}
		switch args[1] {
		case "convert", "repack":
			return cmdConvert(ctx, []string{"-h"}, stdout, stdout)
		case "compress", "encode":
			return cmdCompress(ctx, []string{"-h"}, stdout, stdout)
		case "decompress", "decode":
			return cmdDecompress(ctx, []string{"-h"}, stdout, stdout)
		case "verify":
			return cmdVerify(ctx, []string{"-h"}, stdout, stdout)
		case "bench":
			return cmdBench([]string{"-h"}, stdout, stdout)
		case "version":
			return cmdVersion([]string{"-h"}, stdout, stdout)
		default:
			fmt.Fprintf(stderr, "未知命令: %s\n\n", args[1])
			usage(stderr)
			return 1
		}
	case "version", "-version", "--version":
		return cmdVersion(args[1:], stdout, stderr)
	case "convert", "repack":
		return cmdConvert(ctx, args[1:], stdout, stderr)
	case "compress", "encode":
		return cmdCompress(ctx, args[1:], stdout, stderr)
	case "decompress", "decode":
		return cmdDecompress(ctx, args[1:], stdout, stderr)
	case "verify":
		return cmdVerify(ctx, args[1:], stdout, stderr)
	case "bench":
		return cmdBench(args[1:], stdout, stderr)
	}
	if strings.HasPrefix(first, "-") {
		return cmdCompress(ctx, args, stdout, stderr)
	}
	fmt.Fprintf(stderr, "未知命令: %s\n\n", first)
	usage(stderr)
	return 1
}

func cmdVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setChineseFlagUsage(fs, "solpack version", "显示 solpack 格式版本、libzstd 版本、xxHash SIMD 加速模式与当前 CPU 默认线程配置")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	vStr, vNum := zstdwrap.Version()
	numCPU := runtime.NumCPU()
	fmt.Fprintf(stdout, "solpack v%d | libzstd %s (%d) | stream zstd level=%d strategy=%s long=%d (%s) check=true | xxHash: %s | cpu=%d logical (default threads=%d)\n",
		solpack.FormatVersion, vStr, vNum, zstdwrap.TargetLevel, zstdwrap.TargetStrategy,
		zstdwrap.DefaultWindowLog, formatWindowSize(uint64(1)<<zstdwrap.DefaultWindowLog), xxhashLabel(), numCPU, defaultThreadsForCPU(numCPU))
	return 0
}

func cmdConvert(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	numCPU := runtime.NumCPU()
	autoT, maxT := defaultThreadsForCPU(numCPU), maxBatchThreadsForCPU(numCPU)

	fs := flag.NewFlagSet("convert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setChineseFlagUsage(fs,
		"solpack convert -in <旧版目录|文件> [-out <目标目录|文件>] [选项]  （别名 repack）",
		fmt.Sprintf("将旧版 .json.zst 压缩包流式转换为新版 .slpk.zst（无临时 JSON 落盘，默认严格 XXH3-128 往返校验；检测到 %d 个逻辑核心，自动默认 -threads=%d，上限 %d）", numCPU, autoT, maxT),
	)
	inPath := fs.String("in", "", "`路径` 输入旧版 .json.zst 文件或目录（必填）")
	outPath := fs.String("out", "", "`路径` 输出新版 .slpk.zst 文件或目录（默认保存在输入同目录）")
	threads := fs.Int("threads", autoT, fmt.Sprintf("`数量` 总工作线程数（%d 个逻辑核心的一半，上限 %d）", numCPU, maxT))
	workersAlias := fs.Int("workers", 0, "`数量` -threads 的旧版别名（已废弃）")
	jobs := fs.Int("jobs", 0, "`数量` 并发处理的文件数（0 表示按内存安全策略自动分配）")
	longLog := fs.Int("long", zstdwrap.DefaultWindowLog, "`窗口` Zstd 长距离匹配窗口 windowLog（23 = 8 MiB；0 表示禁用；有效范围 10..31）")
	check := fs.Bool("check", true, "写入并校验 Zstd XXH64 帧完整性校验和 (--check)")
	verify := fs.Bool("verify", true, "转换后自动解压 .slpk.zst 并与原始 JSON 逐字节比对 xxHash (XXH3-128)")
	errorLog := fs.String("error-log", "", "`路径` JSONL 错误日志路径（默认 <输出目录>/solpack_errors.jsonl）")
	failedList := fs.String("failed-list", "", "`路径` 失败输入文件清单路径（默认 <日志目录>/solpack_failed_files.txt；传 \"\" 禁用）")
	failedDir := fs.String("failed-dir", "", "`目录` 失败区块复现 JSON 与失败归档保存目录（默认 <日志目录>/failed_cases；传 \"\" 禁用）")
	fallbackLog := fs.String("fallback-log", "", "`路径` 触发 fallback 的文件研究日志路径（默认 <日志目录>/solpack_fallbacks.jsonl；传 \"\" 禁用）")
	recursive := fs.Bool("recursive", true, "递归检查子目录中的文件（传 -recursive=false 仅扫描顶层目录）")
	pattern := fs.String("pattern", "*"+jsonZstExt, "`通配符` 当 -in 为目录时的文件名匹配模式")
	skipExisting := fs.Bool("skip-existing", true, "跳过已存在的 .slpk.zst 输出文件，支持断点续传（传 -skip-existing=false 强制覆盖）")
	deleteSource := fs.Bool("delete-source", false, "严格校验通过并原子落盘后删除源 .json.zst 文件（默认关闭）")
	shuffle := fs.Bool("shuffle", true, "读取目录内所有文件后随机打乱处理顺序，便于尽早发现全量区间内的异常与 fallback（传 -shuffle=false 按路径顺序处理）")
	seed := fs.Int64("seed", 0, "`整数` 随机打乱种子（0 表示自动生成随机种子，并输出在启动日志中）")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if *inPath == "" {
		fmt.Fprintln(stderr, "错误: 必须指定 -in 参数")
		fs.Usage()
		return 1
	}
	if !validateLongWindowLog(*longLog, stderr) {
		return 1
	}

	seen := visitedFlagMap(fs)
	tVal := *threads
	if *workersAlias > 0 && !seen["threads"] {
		tVal = *workersAlias
	}
	sum := runBatchConvert(ctx, convertConfig{
		InPath: *inPath, OutPath: *outPath, Threads: tVal, Jobs: *jobs,
		Verify: *verify, DisableCheck: !*check, DisableLong: *longLog == 0, LongWindowLog: *longLog,
		ErrorLogPath: *errorLog, FailedListPath: *failedList, DisableFailedList: seen["failed-list"] && *failedList == "",
		FailedDir: *failedDir, DisableFailedDir: seen["failed-dir"] && *failedDir == "",
		FallbackLogPath: *fallbackLog, DisableFallbackLog: seen["fallback-log"] && *fallbackLog == "",
		Recursive: *recursive, Pattern: *pattern, SkipExisting: *skipExisting, DeleteSource: *deleteSource,
		Shuffle: *shuffle, Seed: *seed,
		Stdout: stdout, Stderr: stderr,
	})
	if !sum.ok() {
		return 1
	}
	return 0
}

func cmdCompress(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	numCPU := runtime.NumCPU()
	autoT, maxT := defaultThreadsForCPU(numCPU), maxBatchThreadsForCPU(numCPU)

	fs := flag.NewFlagSet("compress", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setChineseFlagUsage(fs,
		"solpack compress -in <目录|文件> [选项]  （直接运行 solpack -in ... 等效，别名 encode）",
		fmt.Sprintf("将 Solana jsonParsed 区块文件 100%% 字节级无损流式压缩为 .slpk.zst（检测到 %d 个逻辑核心，自动默认 -threads=%d，上限 %d）", numCPU, autoT, maxT),
	)
	inPath := fs.String("in", "", "`路径` 输入 JSON 文件或目录（必填）")
	outPath := fs.String("out", "", "`路径` 输出 .slpk.zst 文件或目录（默认保存在输入同目录）")
	threads := fs.Int("threads", autoT, fmt.Sprintf("`数量` 总工作线程数（%d 个逻辑核心的一半，上限 %d）", numCPU, maxT))
	workersAlias := fs.Int("workers", 0, "`数量` -threads 的旧版别名（已废弃）")
	jobs := fs.Int("jobs", 0, "`数量` 并发处理的文件数（0 表示按内存安全策略自动分配）")
	longLog := fs.Int("long", zstdwrap.DefaultWindowLog, "`窗口` Zstd 长距离匹配窗口 windowLog（23 = 8 MiB；0 表示禁用；有效范围 10..31）")
	check := fs.Bool("check", true, "写入 Zstd XXH64 帧完整性校验和 (--check)")
	verify := fs.Bool("verify", true, "压缩后自动解压并逐字节比对 xxHash (XXH3-128)")
	errorLog := fs.String("error-log", "", "`路径` JSONL 错误日志路径（默认 <输出目录>/solpack_errors.jsonl）")
	failedList := fs.String("failed-list", "", "`路径` 失败输入文件清单路径（默认 <日志目录>/solpack_failed_files.txt；传 \"\" 禁用）")
	failedDir := fs.String("failed-dir", "", "`目录` 失败区块复现 JSON 与失败归档保存目录（默认 <日志目录>/failed_cases；传 \"\" 禁用）")
	recursive := fs.Bool("recursive", true, "递归检查子目录中的文件（传 -recursive=false 仅扫描顶层目录）")
	pattern := fs.String("pattern", "*.json", "`通配符` 当 -in 为目录时的文件名匹配模式")
	skipExisting := fs.Bool("skip-existing", true, "跳过已存在的 .slpk.zst 输出文件（传 -skip-existing=false 强制覆盖）")
	deleteSource := fs.Bool("delete-source", false, "验证通过并原子落盘后删除源 JSON 文件")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if *inPath == "" {
		fmt.Fprintln(stderr, "错误: 必须指定 -in 参数")
		fs.Usage()
		return 1
	}
	if !validateLongWindowLog(*longLog, stderr) {
		return 1
	}

	seen := visitedFlagMap(fs)
	tVal := *threads
	if *workersAlias > 0 && !seen["threads"] {
		tVal = *workersAlias
	}
	sum := runBatchCompress(ctx, compressConfig{
		InPath: *inPath, OutPath: *outPath, Threads: tVal, Jobs: *jobs,
		Verify: *verify, DisableCheck: !*check, DisableLong: *longLog == 0, LongWindowLog: *longLog,
		ErrorLogPath: *errorLog, FailedListPath: *failedList, DisableFailedList: seen["failed-list"] && *failedList == "",
		FailedDir: *failedDir, DisableFailedDir: seen["failed-dir"] && *failedDir == "",
		Recursive: *recursive, Pattern: *pattern, SkipExisting: *skipExisting, DeleteSource: *deleteSource,
		Stdout: stdout, Stderr: stderr,
	})
	if !sum.ok() {
		return 1
	}
	return 0
}

func cmdDecompress(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	numCPU := runtime.NumCPU()
	autoT, maxT := defaultThreadsForCPU(numCPU), maxBatchThreadsForCPU(numCPU)

	fs := flag.NewFlagSet("decompress", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setChineseFlagUsage(fs,
		"solpack decompress -in <目录|文件> [选项]  （别名 decode）",
		fmt.Sprintf("将 .slpk.zst 压缩文件 100%% 字节级无损流式解压还原为 JSON（检测到 %d 个逻辑核心，自动默认 -threads=%d，上限 %d）", numCPU, autoT, maxT),
	)
	inPath := fs.String("in", "", "`路径` 输入 .slpk.zst 文件或目录（必填）")
	outPath := fs.String("out", "", "`路径` 输出 JSON 文件或目录（默认保存在输入同目录）")
	threads := fs.Int("threads", autoT, fmt.Sprintf("`数量` 总工作线程数（%d 个逻辑核心的一半，上限 %d）", numCPU, maxT))
	workersAlias := fs.Int("workers", 0, "`数量` -threads 的旧版别名（已废弃）")
	jobs := fs.Int("jobs", 0, "`数量` 并发处理的文件数（0 表示按内存安全策略自动分配）")
	errorLog := fs.String("error-log", "", "`路径` JSONL 错误日志路径（默认 <输出目录>/solpack_errors.jsonl）")
	failedList := fs.String("failed-list", "", "`路径` 失败输入文件清单路径（默认 <日志目录>/solpack_failed_files.txt；传 \"\" 禁用）")
	recursive := fs.Bool("recursive", true, "递归检查子目录中的文件（传 -recursive=false 仅扫描顶层目录）")
	pattern := fs.String("pattern", "*.slpk.zst", "`通配符` 当 -in 为目录时的文件名匹配模式")
	skipExisting := fs.Bool("skip-existing", true, "跳过已存在的输出 JSON 文件（传 -skip-existing=false 强制覆盖）")
	wantXXHash := fs.Bool("xxhash", false, "计算并输出解压后 JSON 的 xxHash (XXH3-128) 摘要")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if *inPath == "" {
		fmt.Fprintln(stderr, "错误: 必须指定 -in 参数")
		fs.Usage()
		return 1
	}

	seen := visitedFlagMap(fs)
	tVal := *threads
	if *workersAlias > 0 && !seen["threads"] {
		tVal = *workersAlias
	}
	sum := runBatchDecompress(ctx, decompressConfig{
		InPath: *inPath, OutPath: *outPath, Threads: tVal, Jobs: *jobs,
		ErrorLogPath: *errorLog, FailedListPath: *failedList, DisableFailedList: seen["failed-list"] && *failedList == "",
		Recursive: *recursive, Pattern: *pattern, SkipExisting: *skipExisting, WantXXHash: *wantXXHash,
		Stdout: stdout, Stderr: stderr,
	})
	if !sum.ok() {
		return 1
	}
	return 0
}

func cmdVerify(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	numCPU := runtime.NumCPU()
	autoT, maxT := defaultThreadsForCPU(numCPU), maxBatchThreadsForCPU(numCPU)

	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setChineseFlagUsage(fs,
		"solpack verify -in <目录|文件> [-orig <目录|文件>] [选项]",
		fmt.Sprintf("校验 .slpk.zst 压缩包完整性，并在提供或自动检测到原始 JSON 时逐字节比对 xxHash (XXH3-128)（检测到 %d 个逻辑核心，自动默认 -threads=%d，上限 %d）", numCPU, autoT, maxT),
	)
	inPath := fs.String("in", "", "`路径` 待校验的 .slpk.zst 文件或目录（必填）")
	origPath := fs.String("orig", "", "`路径` 用于逐字节比对的原始 JSON 或旧版 .json.zst 文件/目录（可选；默认自动检测同目录同名 .json/.json.zst）")
	threads := fs.Int("threads", autoT, fmt.Sprintf("`数量` 总工作线程数（%d 个逻辑核心的一半，上限 %d）", numCPU, maxT))
	jobs := fs.Int("jobs", 0, "`数量` 并发处理的文件数（0 表示按内存安全策略自动分配）")
	check := fs.Bool("check", true, "强制要求每个 Zstd 帧头包含 XXH64 校验和标志")
	errorLog := fs.String("error-log", "", "`路径` JSONL 错误日志路径（默认 <输入目录>/solpack_errors.jsonl）")
	failedList := fs.String("failed-list", "", "`路径` 失败输入文件清单路径（默认 <日志目录>/solpack_failed_files.txt；传 \"\" 禁用）")
	failedDir := fs.String("failed-dir", "", "`目录` 失败区块复现 JSON 保存目录（默认 <日志目录>/failed_cases；传 \"\" 禁用）")
	recursive := fs.Bool("recursive", true, "递归检查子目录中的文件（传 -recursive=false 仅扫描顶层目录）")
	pattern := fs.String("pattern", "*.slpk.zst", "`通配符` 当 -in 为目录时的文件名匹配模式")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if *inPath == "" {
		fmt.Fprintln(stderr, "错误: 必须指定 -in 参数")
		fs.Usage()
		return 1
	}

	seen := visitedFlagMap(fs)
	sum := runBatchVerify(ctx, verifyConfig{
		InPath: *inPath, OrigPath: *origPath, Threads: *threads, Jobs: *jobs, DisableCheck: !*check,
		ErrorLogPath: *errorLog, FailedListPath: *failedList, DisableFailedList: seen["failed-list"] && *failedList == "",
		FailedDir: *failedDir, DisableFailedDir: seen["failed-dir"] && *failedDir == "",
		Recursive: *recursive, Pattern: *pattern, Stdout: stdout, Stderr: stderr,
	})
	if !sum.ok() {
		return 1
	}
	return 0
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type sectionDiag struct {
	ID        solpack.SectionID
	Name      string
	RawBytes  int
	ZstdBytes int
}

func cmdBench(args []string, stdout, stderr io.Writer) int {
	numCPU := runtime.NumCPU()
	autoW := defaultWorkers()

	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setChineseFlagUsage(fs,
		"solpack bench -file <json文件> [选项]",
		fmt.Sprintf("对单个 Solana jsonParsed 文件运行压缩、解压与往返无损验证性能基准测试（检测到 %d 个逻辑核心，自动默认 -workers=%d）", numCPU, autoW),
	)
	filePath := fs.String("file", "", "`路径` 输入原始 JSON 文件路径（必填）")
	workers := fs.Int("workers", autoW, fmt.Sprintf("`数量` 并行工作协程数（上限 %d）", solpack.MaxWorkers))
	longLog := fs.Int("long", zstdwrap.DefaultWindowLog, "`窗口` Zstd 长距离匹配窗口 windowLog（23 = 8 MiB；0 表示禁用；有效范围 10..31）")
	check := fs.Bool("check", true, "写入 Zstd XXH64 帧完整性校验和 (--check)")
	showSections := fs.Bool("sections", true, "输出各分区的 zstd-L15-lazy 诊断压缩率明细")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 1
	}
	if *filePath == "" {
		fmt.Fprintln(stderr, "错误: 必须指定 -file 参数")
		fs.Usage()
		return 1
	}
	if !validateLongWindowLog(*longLog, stderr) {
		return 1
	}

	w := clampWorkers(*workers)
	vStr, vNum := zstdwrap.Version()
	fmt.Fprintf(stdout, "=== solpack v%d Benchmark (CanonMF zstd L%d %s, long=%d check=%v) ===\n",
		solpack.FormatVersion, zstdwrap.TargetLevel, zstdwrap.TargetStrategy, *longLog, *check)
	fmt.Fprintf(stdout, "Runtime: %s %s/%s (NumCPU=%d, auto=%d, workers=%d)\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), defaultThreads(), w)
	fmt.Fprintf(stdout, "libzstd: %s (%d) | ZSTD_MULTITHREAD=%v | xxHash: %s\n",
		vStr, vNum, zstdwrap.SupportsMultithread(), xxhashLabel())

	tHash := time.Now()
	rawHash, rawLen64, err := hashFile(*filePath)
	if err != nil {
		fmt.Fprintf(stderr, "hash %s: %v\n", *filePath, err)
		return 1
	}
	rawLen := int(rawLen64)
	fmt.Fprintf(stdout, "Input:    %s\n", *filePath)
	fmt.Fprintf(stdout, "RawJSON:  %d B (%.2f MiB) [stream-hash %v]\n", rawLen, mib(rawLen), time.Since(tHash).Round(time.Millisecond))
	fmt.Fprintf(stdout, "XXH3-128: %s\n\n", rawHash)

	tEnc := time.Now()
	bin, err := solpack.EncodeFile(*filePath, solpack.Options{Workers: w})
	encDur := time.Since(tEnc)
	if err != nil {
		fmt.Fprintf(stderr, "EncodeFile failed: %v\n", err)
		return 1
	}
	ci, err := solpack.InspectSections(bin)
	if err != nil {
		fmt.Fprintf(stderr, "InspectSections failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "[1] EncodeFile JSON -> SLPK v%d binary:\n", ci.Version)
	fmt.Fprintf(stdout, "    Blocks: %d | Txs: %d | Sections: %d | Header: %d B | Binary: %d B (%.2f MiB, %.2fx vs raw) | Fallback: %d B\n",
		ci.NumBlocks, ci.NumTxs, len(ci.Sections), ci.HeaderSize, len(bin), mib(len(bin)), float64(rawLen)/float64(len(bin)), inspectFallbackBytes(ci))
	fmt.Fprintf(stdout, "    Time:   %v (%.1f MiB/s raw)\n\n", encDur.Round(time.Millisecond), mib(rawLen)/encDur.Seconds())

	// Canonical multi-frame compression (in-memory & streaming writer) + single-frame ST reference.
	tCompMF := time.Now()
	zstMF, err := solpack.CompressSLPK(bin, w)
	compMFDur := time.Since(tCompMF)
	if err != nil {
		fmt.Fprintf(stderr, "CompressSLPK failed: %v\n", err)
		return 1
	}
	mfFrames, _ := zstdwrap.CountFrames(zstMF)

	var zstStreamBuf bytes.Buffer
	streamCfg := solpack.DefaultStreamZstdConfig(w, *longLog, *check)
	tCompStream := time.Now()
	_, err = solpack.CompressSLPKToWriter(&zstStreamBuf, bin, streamCfg)
	compStreamDur := time.Since(tCompStream)
	if err != nil {
		fmt.Fprintf(stderr, "CompressSLPKToWriter failed: %v\n", err)
		return 1
	}
	zstStream := zstStreamBuf.Bytes()
	streamFrames, _ := zstdwrap.CountFrames(zstStream)

	tCompST := time.Now()
	zstST, err := zstdwrap.CompressLazy15(nil, bin)
	compSTDur := time.Since(tCompST)
	if err != nil {
		fmt.Fprintf(stderr, "CompressLazy15 ST failed: %v\n", err)
		return 1
	}

	// Decompress via BOTH DecompressConcatParallel AND DataDog/zstd NewReader.
	tDecompPar := time.Now()
	binRT, err := zstdwrap.DecompressConcatParallel(nil, zstMF, w)
	decompParDur := time.Since(tDecompPar)
	if err != nil {
		fmt.Fprintf(stderr, "DecompressConcatParallel failed: %v\n", err)
		return 1
	}
	tDecompDD := time.Now()
	rDD := zstdwrap.NewReader(bytes.NewReader(zstMF))
	binDD, err := io.ReadAll(rDD)
	_ = rDD.Close()
	decompDDDur := time.Since(tDecompDD)
	if err != nil || !bytes.Equal(binRT, bin) || !bytes.Equal(binDD, bin) {
		fmt.Fprintf(stderr, "RFC8878 decompress verification failed: err=%v parMatch=%v ddMatch=%v\n",
			err, bytes.Equal(binRT, bin), bytes.Equal(binDD, bin))
		return 2
	}
	binDD = nil

	hW := newVerifyHasher()
	cw := &countingWriter{w: hW}
	tDec := time.Now()
	if err := solpack.DecodeToWriter(binRT, cw, solpack.Options{Workers: w}); err != nil {
		fmt.Fprintf(stderr, "DecodeToWriter failed: %v\n", err)
		return 1
	}
	decDur := time.Since(tDec)

	rtHash := formatXXH3(hW.Sum128())
	matched := int(cw.n) == rawLen && rtHash == rawHash

	fmt.Fprintf(stdout, "[2] Zstd L15 lazy Compression & Roundtrip:\n")
	printMode := func(label string, compBytes int, compTime time.Duration) {
		vsBase := 100.0 * float64(compBytes-baselineLazy15STBytes) / float64(baselineLazy15STBytes)
		fmt.Fprintf(stdout, "    %-40s: %10d B (%6.2f MiB) | ratio=%6.3fx (%5.2f%% raw) | vs base: %+.2f%% | zstd=%5.2fs | tot=%5.2fs\n",
			label, compBytes, mib(compBytes),
			float64(rawLen)/float64(compBytes), 100.0*float64(compBytes)/float64(rawLen),
			vsBase, compTime.Seconds(), (encDur + compTime).Seconds())
	}
	printMode(fmt.Sprintf("CANONICAL RFC8878 Vanilla (%df, W=%d)", mfFrames, w), len(zstMF), compMFDur)
	printMode(fmt.Sprintf("Streaming CanonMF ToWriter (%df, W=%d)", streamFrames, w), len(zstStream), compStreamDur)
	printMode("Single-Frame L15 lazy (ST, long=23)", len(zstST), compSTDur)
	fmt.Fprintf(stdout, "    Decompress + DecodeToWriter         : parZstd=%v (ddStream=%v) | decode=%v (%.1f MiB/s raw) | total_dec=%v\n",
		decompParDur.Round(time.Millisecond), decompDDDur.Round(time.Millisecond),
		decDur.Round(time.Millisecond), mib(rawLen)/decDur.Seconds(), (decompParDur + decDur).Round(time.Millisecond))
	fmt.Fprintf(stdout, "    Roundtrip Verification              : len_ok=%v (%d vs %d) | xxh3_ok=%v (%s)\n",
		int(cw.n) == rawLen, cw.n, rawLen, matched, rtHash)

	if !matched {
		return 2
	}
	if !*showSections {
		return 0
	}

	diags := make([]sectionDiag, len(ci.Sections))
	var wg sync.WaitGroup
	sem := make(chan struct{}, min(w, 6))
	for i, sec := range ci.Sections {
		wg.Add(1)
		go func(idx int, s solpack.SectionInfo) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var zLen int
			if len(s.Data) > 0 {
				if z, err := zstdwrap.CompressFrames([][]byte{s.Data}, 1); err != nil {
					fmt.Fprintf(stderr, "section %s compress error: %v\n", s.Name, err)
				} else {
					zLen = len(z)
				}
			}
			diags[idx] = sectionDiag{ID: s.ID, Name: s.Name, RawBytes: len(s.Data), ZstdBytes: zLen}
		}(i, sec)
	}
	wg.Wait()

	var sumRaw, sumZstd int
	for _, d := range diags {
		sumRaw += d.RawBytes
		sumZstd += d.ZstdBytes
	}
	sort.Slice(diags, func(i, j int) bool {
		if diags[i].ZstdBytes != diags[j].ZstdBytes {
			return diags[i].ZstdBytes > diags[j].ZstdBytes
		}
		return diags[i].RawBytes > diags[j].RawBytes
	})

	fmt.Fprintf(stdout, "\n[3] Per-Section Diagnostic Breakdown (sorted by zstd-L15-lazy bytes):\n")
	fmt.Fprintf(stdout, "| # | Section | Raw Bytes | Raw MiB | Zstd-L15-Lazy B | Zstd MiB | Sec Ratio | Share of Zstd |\n")
	fmt.Fprintf(stdout, "|---:|---|---:|---:|---:|---:|---:|---:|\n")
	for _, d := range diags {
		secRatio, share := 0.0, 0.0
		if d.ZstdBytes > 0 {
			secRatio = float64(d.RawBytes) / float64(d.ZstdBytes)
		}
		if sumZstd > 0 {
			share = 100.0 * float64(d.ZstdBytes) / float64(sumZstd)
		}
		fmt.Fprintf(stdout, "| %2d | `%-21s` | %11d | %7.2f | %15d | %8.2f | %8.2fx | %12.2f%% |\n",
			int(d.ID), d.Name, d.RawBytes, mib(d.RawBytes), d.ZstdBytes, mib(d.ZstdBytes), secRatio, share)
	}
	fmt.Fprintf(stdout, "| -- | **SUM OF SECTIONS** | %11d | %7.2f | %15d | %8.2f | %8.2fx |       100.00%% |\n",
		sumRaw, mib(sumRaw), sumZstd, mib(sumZstd), float64(sumRaw)/float64(sumZstd))
	fmt.Fprintf(stdout, "| -- | **SINGLE-FRAME ST** | %11d | %7.2f | %15d | %8.2f | %8.2fx | delta %+d B |\n",
		len(bin), mib(len(bin)), len(zstST), mib(len(zstST)), float64(len(bin))/float64(len(zstST)), len(zstST)-sumZstd)
	fmt.Fprintf(stdout, "| -- | **RFC8878 (%2df)**    | %11d | %7.2f | %15d | %8.2f | %8.2fx | delta %+d B |\n",
		mfFrames, len(bin), mib(len(bin)), len(zstMF), mib(len(zstMF)), float64(len(bin))/float64(len(zstMF)), len(zstMF)-sumZstd)
	return 0
}

func mib(b int) float64 { return float64(b) / (1024 * 1024) }
