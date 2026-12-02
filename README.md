<div align="center">

# solpack

**100% 字节级无损 Solana `jsonParsed` 区块归档压缩工具（SLPK v9）**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)
[![Format](https://img.shields.io/badge/Format-SLPK%20v9%20%2B%20RFC%208878%20Zstd-2ea44f)](#slpk-v9-架构与格式概览)

简体中文 | [English](README_EN.md)

</div>

---

`solpack` 是专为 Solana `jsonParsed`（如每文件 1000 个区块的 JSON 数组）设计的高性能、**100% 字节级无损**列式归档压缩工具与 Go 库。通过将区块 JSON 结构化拆分为 12 个高同质性列式分区（SLPK v9 容器），再交由标准 RFC 8878 Zstd（`libzstd` v1.5.7，Level 15 `lazy`、`--long=27`、`--check`）流式多帧压缩，在真实主网数据上实现 **48x–73x（平均 59.4x）** 的超高压缩比，同时保持 **1.22 GiB/s 压缩** 与 **2.01 GiB/s 解压** 的吞吐速度，并保证解压还原后与原始 JSON **逐字节完全一致**（包括空白、键序、浮点数格式、转义序列与异常回退区块）。

## 核心特性

- **100% 字节级无损还原**：保留原始 JSON 顶层分隔符、键顺序、数字/浮点数表示、字符串转义及所有边缘结构；无法结构化的非常规区块/交易自动进入无损回退流，确保任意合法 JSON 均可逐字节还原。
- **极致压缩比**：在 41.86 GB（16 个主网 1000 区块文件）语料上将总体积从 **41.86 GB** 压缩至 **704.58 MB**，平均压缩比达 **59.406x**，较直接 `zstd -15` 缩小 **5.33 倍**。
- **高吞吐与低内存占用**：基于 31 分片并行文件流式解析（`EncodeFile`）与滑动窗口无锁渲染（`DecodeToWriter`），无需在堆上一次性持有完整原始 JSON；32 线程下实现 **1.22 GiB/s** 端到端压缩与 **2.01 GiB/s** 解压。
- **严格标准 RFC 8878 Zstd 输出**：零嵌套压缩，输出为纯标准多帧拼接 Zstd 流（单帧窗口 ≤ 128 MiB，默认携带 XXH64 帧校验和），可直接被任意标准 `zstd` 工具或 `DataDog/zstd` 读取。
- **跨线程位级确定性**：无论 `-threads` / `-workers` 设为 1 还是 32，输出的 `.slpk.zst` 文件保证 **100% 逐字节完全一致**（`W=32 == W=1`）。
- **生产级安全保障**：
  - 默认压缩后立即执行流式解压与 **SIMD 加速 XXH3-128**（AVX-512 / AVX2 / SSE2 / NEON）逐字节校验（`-verify=true`）。
  - 原子临时文件写入（`.tmp` -> 校验通过 -> 重命名落盘），出错不残留半成品文件。
  - 完善的失败诊断：仅在出错时生成 `solpack_errors.jsonl`、失败文件清单 `solpack_failed_files.txt` 及最小失败区块复现样例目录 `failed_cases/`。

## 实测性能基准

测试环境：AMD Ryzen 9 7945HX（16 核 32 线程），Go 1.27.1，CGO + `libzstd` 1.5.7（`L15 lazy`, `--long=27`, `--check`），`W=32`。

### 1. 单文件对比（`Solana_476574000-476574999.json`，1,523,506,342 B / 1.45 GiB）

| 方案 | 压缩后体积 | 压缩比 | 占原体积 | 编码 + Zstd 耗时 | 解压 + 还原耗时 | 峰值 RSS（编/解） |
|---|---:|---:|---:|---:|---:|---:|
| 原始 `zstd -15`（单线程） | 168.05 MB | 9.07x | 11.03% | — | — | — |
| `solpack` v8 基线（CanonMF） | 31,619,548 B | 48.182x | 2.08% | 2.002s | 1.481s | 1,932 / 941 MiB |
| **`solpack` v9（CanonMF）** | **31,539,347 B** | **48.305x** | **2.07%** | **1.275s**（CLI bench `1.17s`） | **854ms**（CLI bench `802ms`） | **1,567 / 834 MiB** |

> 相比直接 `zstd -15`，SLPK v9 体积缩小 **5.33 倍**；相比 v8 基线，体积进一步减少 `80,201 B`，流式编码提速 **1.57x**（`-36.3%`），流式解压提速 **1.73x**（`-42.3%`），峰值内存分别下降 **365 MiB** 与 **107 MiB**。

### 2. 全量 16 文件主网语料测试（总计 41.86 GB / 38.98 GiB）

| 数据文件（1000 区块/文件） | 原始体积 (B) | SLPK v9 `.slpk.zst` (B) | 压缩比 | 压缩耗时 | 纯解压耗时 | XXH3-128 校验 |
|---|---:|---:|---:|---:|---:|:---:|
| `Solana_435090000-435090999.json` | 2,437,940,945 | 44,251,633 | 55.093x | 1.899s | 1.201s | PASS |
| `Solana_443926000-443926999.json` | 2,569,003,624 | 46,197,610 | 55.609x | 2.070s | 1.260s | PASS |
| `Solana_444069000-444069999.json` | 2,758,064,727 | 48,633,168 | 56.712x | 2.093s | 1.311s | PASS |
| `Solana_444316000-444316999.json` | 2,668,670,645 | 46,117,336 | 57.867x | 2.122s | 1.400s | PASS |
| `Solana_444392000-444392999.json` | 2,867,896,508 | 45,768,179 | 62.661x | 2.170s | 1.385s | PASS |
| `Solana_446580000-446580999.json` | 3,191,156,378 | 52,265,048 | 61.057x | 2.408s | 1.601s | PASS |
| `Solana_446628000-446628999.json` | 3,006,740,922 | 46,100,055 | 65.222x | 2.618s | 1.357s | PASS |
| `Solana_450778000-450778999.json` | 3,539,210,616 | 48,503,976 | 72.967x | 2.218s | 1.467s | PASS |
| `Solana_452822000-452822999.json` | 2,972,130,037 | 45,929,254 | 64.711x | 2.157s | 1.282s | PASS |
| `Solana_453437000-453437999.json` | 2,952,683,718 | 46,861,640 | 63.009x | 2.184s | 1.289s | PASS |
| `Solana_454116000-454116999.json` | 3,189,184,546 | 44,938,090 | 70.968x | 2.246s | 1.384s | PASS |
| `Solana_461337000-461337999.json` | 2,075,341,294 | 42,578,111 | 48.742x | 1.671s | 1.026s | PASS |
| `Solana_462087000-462087999.json` | 2,512,660,409 | 42,803,688 | 58.702x | 1.884s | 1.060s | PASS |
| `Solana_462977000-462977999.json` | 2,141,565,479 | 43,285,560 | 49.475x | 1.790s | 942ms | PASS |
| `Solana_476497000-476497999.json` | 1,450,472,942 | 28,809,533 | 50.347x | 1.285s | 706ms | PASS |
| `Solana_476574000-476574999.json` | 1,523,506,342 | 31,539,347 | 48.305x | 1.253s | 766ms | PASS |
| **合计（16 文件，38.98 GiB）** | **41,856,229,132** | **704,582,228** | **59.406x** | **32.068s (`1.22 GiB/s`)** | **19.436s (`2.01 GiB/s`)** | **16/16 PASS** |

## SLPK v9 架构与格式概览

`solpack` 采用两阶段架构：**领域列式无损编码（SLPK v9）+ 规范多帧标准 Zstd 压缩（CanonMF）**。

```text
原始 Solana jsonParsed 文件 (.json)
   │
   ▼  [1] 31 分片并行 ReadAt 流式扫描 -> Flat-POD Arena（零完整 JSON 堆缓存）
   ▼  [2] 64 分片并行构建全局 Pubkey / Blockhash 字典与本地->全局重映射
   ▼  [3] 12 个确定性列式分区并行编码（SLPK v9 二进制容器，零嵌套压缩）
   ▼  [4] 按分区边界切分为标准 RFC 8878 多帧 -> 内存受限并行 Zstd L15 lazy 压缩
   │
   ▼
归档文件 (.slpk.zst)
```

SLPK v9 容器包含 12 个按规范顺序排列的分区：

| ID | 分区名称 | 说明 |
|---:|---|---|
| 1 | `framing` | 顶层 JSON 边界/分隔符与非常规区块/交易无损回退流 |
| 2 | `block_headers` | 差分编码的区块头（`blockHeight` / `blockNumber` / `blockTime` / `parentSlot`） |
| 3 | `blockhashes` | 唯一 32 字节区块哈希原始表 |
| 4 | `pubkey_dict` | Rev32Rice 排序全局公钥字典 + Top-16 PDA1 + 显式 ATA 推导编码 |
| 6 | `tx_meta_accounts` | 交易标志位、账户权限、LUT 缓存、静态账户、Fee / CU / Cost / RBH |
| 7 | `sol_balances` | 按时间顺序的状态化 SOL 余额差分流 |
| 8 | `token_balances` | 按时间顺序的状态化 SPL Token 余额差分流（含精确 Ryu `uiAmount` 还原） |
| 9 | `parsed_instrs` | 指令拓扑布局（含 ATA4 折叠）、Top-13 解析指令模板与通用 JSON 编码 |
| 10 | `raw_instr_accounts` | 按 `ProgramGID` 分组的原始指令账户列表（Const/AK0 + TupleDict） |
| 11 | `raw_instr_data` | 按程序分组的原始指令数据（CB2 码本 + SpanDedup + VecUnroll + Greedy6 + SelBT） |
| 12 | `returndata_keyorder` | ReturnData 与紧凑 JSON 键序置换流 |
| 5 | `signatures` | 末尾独立存放的 S4 签名分区（高熵数据隔离，避免干扰前序字典匹配） |

## 环境要求与编译安装

### 前置依赖

`solpack` 通过 CGO 静态链接 `github.com/DataDog/zstd` 内置的 `libzstd`（v1.5.7），因此构建需要 **Go 1.27+** 与 **C 编译器（GCC）**：

- **Windows**：安装 [MSYS2](https://www.msys2.org/) 或 MinGW-w64（确保 `gcc` 在 `PATH` 中），并启用 `CGO_ENABLED=1`。
- **Linux（Ubuntu / Debian）**：
  ```bash
  sudo apt-get update && sudo apt-get install -y build-essential
  ```
- **macOS**：
  ```bash
  xcode-select --install
  ```

### 从源码编译

```bash
git clone https://github.com/<your-username>/solpack.git
cd solpack

# Linux / macOS
CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o solpack ./cmd/solpack

# Windows (PowerShell)
$env:CGO_ENABLED="1"
go build -trimpath -ldflags="-s -w" -o solpack.exe ./cmd/solpack
```

验证编译结果：

```bash
./solpack version
```

输出示例：

```text
solpack v9 | libzstd 1.5.7 (10507) | stream zstd level=15 strategy=lazy long=27 (128 MiB) check=true | xxHash: xxh3-128 (AVX-512+AVX2) | cpu=32 logical (default threads=16)
```

## CLI 使用指南

`solpack` 自动检测逻辑核心数并将默认 `-threads` 设为逻辑核心数的一半（匹配物理核心，避免多文件批量任务过度抢占资源）。

### 1. 压缩（默认模式 / `compress` / 别名 `encode`）

直接传入 `-in` 即进入压缩模式，支持单文件或目录批量递归压缩：

```bash
# 压缩单个文件（默认输出到同目录 .slpk.zst，自动启用 XXH3-128 往返校验）
solpack -in ./Solana_476574000-476574999.json

# 批量递归压缩整个目录到指定输出目录，使用 16 线程
solpack compress -in ./raw_blocks -out ./archived_blocks -threads 16

# 验证通过并原子落盘后自动删除源 JSON 文件（谨慎使用）
solpack compress -in ./raw_blocks -out ./archived_blocks -verify=true -delete-source=true

# 强制覆盖已存在的 .slpk.zst 文件，仅扫描顶层目录
solpack compress -in ./raw_blocks -recursive=false -skip-existing=false
```

### 2. 解压（`decompress` / 别名 `decode`）

```bash
# 解压单个归档并输出还原后 JSON 的 XXH3-128 摘要
solpack decompress -in ./Solana_476574000-476574999.slpk.zst -out ./restored.json -xxhash=true

# 批量递归解压目录
solpack decode -in ./archived_blocks -out ./restored_blocks -threads 16
```

### 3. 校验（`verify`）

校验 Zstd 帧头校验和（XXH64）与容器完整性；若提供 `-orig` 或同目录存在同名 `.json`，将自动执行逐字节 XXH3-128 校验：

```bash
# 校验整个归档目录并与原始 JSON 目录逐字节比对
solpack verify -in ./archived_blocks -orig ./raw_blocks -threads 16

# 无原始 JSON 时仅校验归档完整性与可解码性
solpack verify -in ./Solana_476574000-476574999.slpk.zst
```

### 4. 单文件性能基准（`bench`）

对单个 JSON 文件测试编码、多帧/流式/单帧 Zstd 压缩、并行解压、逐字节往返校验与各分区压缩率诊断明细：

```bash
solpack bench -file ./Solana_476574000-476574999.json -workers 32
```

### 常用参数一览

| 参数 | 适用子命令 | 默认值 | 说明 |
|---|---|---|---|
| `-in <路径>` | `compress` / `decompress` / `verify` | 必填 | 输入文件或目录 |
| `-out <路径>` | `compress` / `decompress` | 输入同目录 | 输出文件或目录 |
| `-orig <路径>` | `verify` | 自动检测同目录 `.json` | 用于逐字节比对的原始 JSON 文件或目录 |
| `-file <路径>` | `bench` | 必填 | 基准测试输入 JSON 文件 |
| `-threads N` | `compress` / `decompress` / `verify` | `max(NumCPU/2, 1)` | 总工作线程数（上限 `max(NumCPU, 32)`） |
| `-jobs N` | `compress` / `decompress` / `verify` | `0`（自动） | 并发处理的文件数；`0` 按内存安全策略自动分配（`totalThreads/4`） |
| `-long W` | `compress` / `bench` | `27`（128 MiB） | Zstd 长距离匹配窗口 `windowLog`（`0` 禁用，范围 `10..31`） |
| `-check` | `compress` / `verify` / `bench` | `true` | 写入/校验 Zstd XXH64 帧完整性校验和 |
| `-verify` | `compress` | `true` | 压缩后自动解压并逐字节比对 XXH3-128 |
| `-delete-source` | `compress` | `false` | 校验通过并原子落盘后删除源 JSON 文件 |
| `-recursive` | `compress` / `decompress` / `verify` | `true` | 递归扫描子目录 |
| `-pattern` | `compress` / `decompress` / `verify` | `*.json` / `*.slpk.zst` | 目录扫描的文件名通配符 |
| `-skip-existing` | `compress` / `decompress` | `true` | 跳过已存在的非空输出文件 |
| `-xxhash` | `decompress` | `false` | 输出解压后 JSON 的 XXH3-128 摘要 |
| `-error-log` | `compress` / `decompress` / `verify` | `<输出目录>/solpack_errors.jsonl` | JSONL 错误日志路径（仅出错时创建） |
| `-failed-list` | `compress` / `decompress` / `verify` | `<日志目录>/solpack_failed_files.txt` | 失败输入文件清单（传 `""` 禁用） |
| `-failed-dir` | `compress` / `verify` | `<日志目录>/failed_cases` | 失败区块复现 JSON 与失败归档保存目录（传 `""` 禁用） |

> 查看完整中文帮助：`solpack -h` 或 `solpack <子命令> -h`。

## Go SDK 使用示例

`pkg/solpack` 提供直接面向文件、字节切片与流式 `io.Reader` / `io.Writer` 的无损编解码接口：

```go
package main

import (
	"log"
	"os"

	"solpack/pkg/solpack"
)

func main() {
	// 1. 流式编码 JSON 文件为 SLPK v9 容器（不将完整原始 JSON 读入堆内存）
	slpkBin, err := solpack.EncodeFile("Solana_476574000-476574999.json", solpack.Options{Workers: 16})
	if err != nil {
		log.Fatal(err)
	}

	// 2. 使用规范多帧 RFC 8878 Zstd (L15 lazy, --long=27, --check) 压缩
	archive, err := solpack.CompressSLPK(slpkBin, 16)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("Solana_476574000-476574999.slpk.zst", archive, 0o644); err != nil {
		log.Fatal(err)
	}

	// 3. 流式解压并逐字节还原到目标文件
	in, err := os.Open("Solana_476574000-476574999.slpk.zst")
	if err != nil {
		log.Fatal(err)
	}
	defer in.Close()

	out, err := os.Create("restored.json")
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()

	if err := solpack.DecompressStreamToWriter(in, out, solpack.Options{Workers: 16}); err != nil {
		log.Fatal(err)
	}
}
```

## 项目结构

```text
.
├── cmd/
│   ├── solpack/          # 生产级 CLI（批处理压缩/解压/校验/基准/错误诊断）
│   ├── verify/           # 独立合规性、无损审计与对抗性测试工具
│   └── baseline/         # 纯 Zstd 基准测试工具
├── pkg/
│   └── solpack/          # SLPK v9 核心编解码库（流式解析、12 分区编码、并行渲染）
├── internal/
│   └── zstdwrap/         # libzstd CGO 封装（流式/多帧并行编解码、RFC 8878 校验）
├── tools/
│   └── profiler/         # Solana jsonParsed 结构与边缘案例统计分析器
├── CHANGELOG.md
├── CONTRIBUTING.md
└── LICENSE               # GNU GPL v3.0
```

## 测试与验证

```bash
# 静态检查
CGO_ENABLED=1 go vet ./pkg/... ./internal/... ./cmd/...

# 全量单元测试 + 数据竞争检测（含对抗性无损语料与 CLI 端到端测试）
CGO_ENABLED=1 go test -race -count=1 ./pkg/... ./internal/... ./cmd/...

# 独立对抗性合规套件
CGO_ENABLED=1 go run ./cmd/verify adversarial -workers 16
```

## 许可证

本项目基于 [GNU General Public License v3.0 (GPL-3.0)](LICENSE) 开源。
