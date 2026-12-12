<div align="center">

# solpack

**100% 字节级无损 Solana `jsonParsed` 区块归档压缩与格式转换工具（SLPK v11）**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)
[![Format](https://img.shields.io/badge/Format-SLPK%20v11%20%2B%20RFC%208878%20Zstd-2ea44f)](#slpk-v11-架构与格式概览)

简体中文 | [English](README_EN.md)

</div>

---

`solpack` 是专为 Solana `jsonParsed`（如每文件 1000 个区块的 JSON 数组或旧版 `.json.zst` 归档）设计的高性能、**100% 字节级无损**列式归档压缩与格式转换工具及 Go 库。通过将区块 JSON 结构化拆分为 12 个高同质性列式分区（**SLPK v11** 容器，仅保留 v11 实现，不做旧版本向后兼容），再交由标准 RFC 8878 Zstd（`libzstd` v1.5.7，Level 15 `lazy`、`--long=23`（8 MiB 窗口）、`--check`）流式多帧压缩，在真实主网数据上实现 **48x–79x** 的超高压缩比，同时保证解压还原后与原始 JSON **逐字节完全一致**（包括空白、键序、浮点数格式、转义序列、Epoch 边界 `numRewardPartitions` 字段与异常回退区块）。

## 核心特性

- **100% 字节级无损还原**：保留原始 JSON 顶层分隔符、任意键顺序、数字/浮点数表示、字符串转义、Epoch 边界 `numRewardPartitions` 及全范围 `uint64`（含 $10^{19}$）代币余额；非常规区块/交易自动进入无损回退流并可记录到 `solpack_fallbacks.jsonl` 以便研究。
- **极致压缩比与低内存占用**：在真实主网 1000 区块文件上较原始 JSON 压缩 **48x–79x**，较旧版 `.json.zst` 再缩小 **3.8x–5.4x（节省 74%–81% 空间）**；默认 `--long=23`（8 MiB 窗口）大幅降低多文件并发内存占用。
- **流式格式转换器（`convert` / `repack`）**：直接将旧版 `.json.zst` 流式转换为 `.slpk.zst`（零临时 JSON 落盘、零完整 JSON 堆缓存），默认随机打乱扫描文件顺序（`-shuffle=true`）以便在全量数据中快速暴露异常。
- **严格标准 RFC 8878 Zstd 输出**：零嵌套压缩，输出为纯标准多帧拼接 Zstd 流（默认单帧窗口 ≤ 8 MiB，携带 XXH64 帧校验和），可直接被任意标准 `zstd` 工具或 `DataDog/zstd` 读取。
- **跨线程位级确定性**：无论 `-threads` / `-workers` 设为 1 还是 32，输出的 `.slpk.zst` 文件保证 **100% 逐字节完全一致**（`W=32 == W=1`）。
- **生产级安全保障**：
  - 默认压缩/转换后立即从磁盘读回执行流式解压与 **SIMD 加速 XXH3-128**（AVX-512 / AVX2 / SSE2 / NEON）逐字节比对（`-verify=true`）。
  - 原子临时文件写入（`.tmp` -> 校验通过 -> 重命名落盘），出错不残留半成品文件。
  - 完善的失败与回退诊断：出错时即时 `fsync` 写入 `solpack_errors.jsonl`、失败文件清单 `solpack_failed_files.txt` 及最小差异区块复现目录 `failed_cases/`；触发 fallback 时写入 `solpack_fallbacks.jsonl`。

## SLPK v11 架构与格式概览

> **版本策略**：`solpack` 仅实现并支持 **`FormatVersion = 11`**（`InspectSections` 严格拒绝任何非 `11` 版本），不保留任何旧版本兼容代码。

`solpack` 采用两阶段架构：**领域列式无损编码（SLPK v11）+ 规范多帧标准 Zstd 压缩（CanonMF）**。

```text
原始 Solana jsonParsed (.json 或旧版 .json.zst)
   │
   ▼  [1] 流式扫描（ReadAt 31 分片或流式分批解析）-> Flat-POD Arena（零完整 JSON 堆缓存）
   ▼  [2] 64 分片并行构建全局 Pubkey / Blockhash 字典（严格无环分层：Base -> PDA1 -> ATA）
   ▼  [3] 12 个确定性列式分区并行编码（SLPK v11 二进制容器，零嵌套压缩）
   ▼  [4] 按分区边界切分为标准 RFC 8878 多帧 -> 内存受限并行 Zstd L15 lazy (--long=23 --check)
   │
   ▼
归档文件 (.slpk.zst)
```

SLPK v11 容器包含 12 个按规范顺序排列的分区：

| ID | 分区名称 | 说明 |
|---:|---|---|
| 1 | `framing` | 顶层 JSON 边界/分隔符与非常规区块/交易无损回退流 |
| 2 | `block_headers` | 差分编码的区块头（`blockHeight` / `blockNumber` / `blockTime` / `parentSlot` / 可选 Epoch 边界 `numRewardPartitions` 及键位） |
| 3 | `blockhashes` | 唯一 32 字节区块哈希原始表 |
| 4 | `pubkey_dict` | Rev32Rice 排序全局公钥字典 + Top-16 PDA1 + 显式 ATA（严格无环三层 `Base -> PDA1 -> ATA`） |
| 6 | `tx_meta_accounts` | 交易标志位、账户权限、LUT 缓存、静态账户、Fee / CU / Cost / RBH |
| 7 | `sol_balances` | 按时间顺序的状态化 SOL 余额差分流 |
| 8 | `token_balances` | 按时间顺序的状态化 SPL Token 余额差分流（完整 `uint64` 含 $10^{19}$ + 精确 Ryu `uiAmount` 还原） |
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
solpack v11 | libzstd 1.5.7 (10507) | stream zstd level=15 strategy=lazy long=23 (8 MiB) check=true | xxHash: xxh3-128 (AVX-512+AVX2) | cpu=32 logical (default threads=16)
```

## CLI 使用指南

`solpack` 自动检测逻辑核心数并将默认 `-threads` 设为逻辑核心数的一半（可通过 `-threads 32` 指定满核运行）。

### 1. 格式转换（`convert` / 别名 `repack`）

将旧版 `.json.zst` 批量流式转换为新版 SLPK v11 `.slpk.zst`（无临时 JSON 落盘，默认随机打乱顺序并启用严格 XXH3-128 往返校验）：

```bash
# 32 线程随机打乱顺序批量转换目录，严格 XXH3-128 校验并记录错误与 fallback
solpack convert -in ./legacy_json_zst -out ./solpack_v11 -threads 32 -shuffle=true -verify=true -check=true

# 按字典顺序处理或指定随机种子复现顺序
solpack convert -in ./legacy_json_zst -out ./solpack_v11 -threads 32 -shuffle=false
solpack convert -in ./legacy_json_zst -out ./solpack_v11 -threads 32 -seed 42
```

### 2. 压缩（默认模式 / `compress` / 别名 `encode`）

```bash
# 压缩单个 JSON 文件
solpack -in ./Solana_476574000-476574999.json

# 批量递归压缩目录
solpack compress -in ./raw_blocks -out ./archived_blocks -threads 16
```

### 3. 解压（`decompress` / 别名 `decode`）

```bash
# 解压单个归档并输出还原后 JSON 的 XXH3-128 摘要
solpack decompress -in ./Solana_476574000-476574999.slpk.zst -out ./restored.json -xxhash=true

# 批量递归解压目录
solpack decode -in ./archived_blocks -out ./restored_blocks -threads 16
```

### 4. 校验（`verify`）

校验 Zstd 帧头校验和（XXH64）与 SLPK v11 容器完整性；`-orig` 支持直接指向原始 `.json` 或旧版 `.json.zst` 文件/目录进行逐字节 XXH3-128 比对：

```bash
# 与原始 JSON 或旧版 .json.zst 目录逐字节比对
solpack verify -in ./solpack_v11 -orig ./legacy_json_zst -threads 32

# 无原始文件时仅校验归档完整性与可解码性
solpack verify -in ./Solana_476574000-476574999.slpk.zst
```

### 5. 单文件性能基准（`bench`）

```bash
solpack bench -file ./Solana_476574000-476574999.json -workers 32
```

### 常用参数一览

| 参数 | 适用子命令 | 默认值 | 说明 |
|---|---|---|---|
| `-in <路径>` | `convert` / `compress` / `decompress` / `verify` | 必填 | 输入文件或目录 |
| `-out <路径>` | `convert` / `compress` / `decompress` | 输入同目录 | 输出文件或目录 |
| `-orig <路径>` | `verify` | 自动检测同目录 `.json` / `.json.zst` | 用于逐字节比对的原始 JSON 或 `.json.zst` 文件/目录 |
| `-file <路径>` | `bench` | 必填 | 基准测试输入 JSON 文件 |
| `-threads N` | `convert` / `compress` / `decompress` / `verify` | `max(NumCPU/2, 1)` | 总工作线程数（上限 `max(NumCPU, 32)`） |
| `-jobs N` | `convert` / `compress` / `decompress` / `verify` | `0`（自动） | 并发处理的文件数；`0` 按内存安全策略自动分配（`totalThreads/4`） |
| `-shuffle` | `convert` | `true` | 读取目录内全部文件后随机打乱顺序处理 |
| `-seed N` | `convert` | `0`（自动随机） | 随机打乱种子（`0` 为自动加密随机种子） |
| `-long W` | `convert` / `compress` / `bench` | `23`（8 MiB） | Zstd 长距离匹配窗口 `windowLog`（`0` 禁用，范围 `10..31`） |
| `-check` | `convert` / `compress` / `verify` / `bench` | `true` | 写入/校验 Zstd XXH64 帧完整性校验和 |
| `-verify` | `convert` / `compress` | `true` | 落盘前自动解压并逐字节比对 XXH3-128 |
| `-delete-source` | `convert` / `compress` | `false` | 校验通过并原子落盘后删除源文件 |
| `-recursive` | `convert` / `compress` / `decompress` / `verify` | `true` | 递归扫描子目录 |
| `-pattern` | `convert` / `compress` / `decompress` / `verify` | `*.json.zst` / `*.json` / `*.slpk.zst` | 目录扫描的文件名通配符 |
| `-skip-existing` | `convert` / `compress` / `decompress` | `true` | 跳过已存在的非空输出文件（支持断点续传） |
| `-xxhash` | `decompress` | `false` | 输出解压后 JSON 的 XXH3-128 摘要 |
| `-error-log` | `convert` / `compress` / `decompress` / `verify` | `<输出目录>/solpack_errors.jsonl` | JSONL 错误日志路径（仅出错时创建） |
| `-failed-list` | `convert` / `compress` / `decompress` / `verify` | `<日志目录>/solpack_failed_files.txt` | 失败输入文件清单（传 `""` 禁用） |
| `-failed-dir` | `convert` / `compress` / `verify` | `<日志目录>/failed_cases` | 失败区块复现 JSON 与失败归档保存目录（传 `""` 禁用） |
| `-fallback-log` | `convert` | `<日志目录>/solpack_fallbacks.jsonl` | 触发 fallback 的文件研究日志（仅出现 fallback 时创建；传 `""` 禁用） |

## Go SDK 使用示例

```go
package main

import (
	"log"
	"os"

	"solpack/pkg/solpack"
)

func main() {
	// 1. 流式编码 JSON 文件为 SLPK v11 容器（不将完整原始 JSON 读入堆内存）
	slpkBin, err := solpack.EncodeFile("Solana_476574000-476574999.json", solpack.Options{Workers: 16})
	if err != nil {
		log.Fatal(err)
	}

	// 2. 使用规范多帧 RFC 8878 Zstd (L15 lazy, --long=23, --check) 压缩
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
│   ├── solpack/          # CLI（格式转换 convert / 压缩 / 解压 / 校验 / 基准 / 错误与 fallback 诊断）
│   ├── verify/           # 独立合规性、无损审计与对抗性测试工具
│   └── baseline/         # 纯 Zstd 基准测试工具
├── pkg/
│   └── solpack/          # SLPK v11 核心编解码库（流式解析、12 分区编码、并行渲染）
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

本项目遵循 [GNU General Public License v3.0 (GPL-3.0)](LICENSE) 协议开源。
