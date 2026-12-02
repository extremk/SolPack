<div align="center">

# solpack

**100% Byte-for-Byte Lossless Solana `jsonParsed` Block Archive Compressor (SLPK v9)**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)
[![Format](https://img.shields.io/badge/Format-SLPK%20v9%20%2B%20RFC%208878%20Zstd-2ea44f)](#slpk-v9-architecture--format-overview)

[简体中文](README.md) | English

</div>

---

`solpack` is a high-throughput, **100% byte-for-byte lossless** columnar archive compressor and Go library purpose-built for Solana `jsonParsed` block dumps (e.g. 1,000-block JSON arrays per file). By decomposing JSON blocks into 12 homogeneous columnar sections (SLPK v9 container) and compressing them into standard RFC 8878 concatenated Zstd frames (`libzstd` v1.5.7, Level 15 `lazy`, `--long=27`, `--check`), `solpack` achieves **48x–73x (59.4x avg)** compression on real mainnet data at **1.22 GiB/s encode** and **2.01 GiB/s decode**, while reproducing the original JSON **byte-for-byte identically**.

## Key Highlights

- **100% Byte-Exact Lossless**: Preserves top-level framing/separators, arbitrary JSON key orders, float formatting (Ryu/Python `.0`/scientific notation), string escapes, and falls back losslessly for non-standard blocks or transactions.
- **Extreme Compression Ratio**: Compresses a **41.86 GB** (38.98 GiB) 16-file mainnet corpus down to **704.58 MB** — **59.406x** average compression, **5.33x smaller** than raw `zstd -15`.
- **High Throughput & Low Memory**: 31-stripe parallel `ReadAt` streaming parser (`EncodeFile`) and sliding-window work-stealing renderer (`DecodeToWriter`) avoid holding the full raw JSON on the heap; achieves **1.22 GiB/s** encode+zstd and **2.01 GiB/s** decode at 32 workers.
- **Strict RFC 8878 Vanilla Zstd Output**: Zero nested compression. Outputs standard concatenated Zstd frames (window ≤ 128 MiB, XXH64 frame checksums enabled) readable by any standard `zstd` decoder or `DataDog/zstd`.
- **Bit-Deterministic Across Worker Counts**: Produces **bit-identical** `.slpk.zst` archives regardless of concurrency (`W=32 == W=1`).
- **Production-Safe CLI**:
  - Automatic post-compress **SIMD XXH3-128** (AVX-512 / AVX2 / SSE2 / NEON) byte-exact verification (`-verify=true`).
  - Atomic temporary writes (`.tmp` -> verify -> rename) with zero partial artifacts left on failure.
  - Structured diagnostics created only on errors: `solpack_errors.jsonl`, `solpack_failed_files.txt`, and minimal failing block repro JSONs in `failed_cases/`.

## Verified Benchmarks

Test machine: AMD Ryzen 9 7945HX (16C/32T), Go 1.27.1, CGO + `libzstd` 1.5.7 (`L15 lazy`, `--long=27`, `--check`), `W=32`.

### 1. Single-File Comparison (`Solana_476574000-476574999.json`, 1,523,506,342 B / 1.45 GiB)

| Method | Compressed Size | Ratio | % of Raw | Encode + Zstd | Decode + Render | Peak RSS (Enc / Dec) |
|---|---:|---:|---:|---:|---:|---:|
| Raw `zstd -15` (ST) | 168.05 MB | 9.07x | 11.03% | — | — | — |
| `solpack` v8 baseline (CanonMF) | 31,619,548 B | 48.182x | 2.08% | 2.002s | 1.481s | 1,932 / 941 MiB |
| **`solpack` v9 (CanonMF)** | **31,539,347 B** | **48.305x** | **2.07%** | **1.275s** (CLI bench `1.17s`) | **854ms** (CLI bench `802ms`) | **1,567 / 834 MiB** |

> SLPK v9 is **5.33x smaller** than raw `zstd -15`. Compared to the v8 baseline, it saves an additional `80,201 B`, speeds up streaming encode by **1.57x** (`-36.3%`) and streaming decode by **1.73x** (`-42.3%`), and cuts Peak RSS by **365 MiB** (encode) and **107 MiB** (decode).

### 2. Full 16-File Mainnet Corpus (41.86 GB / 38.98 GiB Total)

| File (1,000 blocks/file) | Raw Bytes | SLPK v9 `.slpk.zst` (B) | Ratio | Enc + Zstd | Decode Only | XXH3-128 |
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
| **TOTAL (16 files, 38.98 GiB)** | **41,856,229,132** | **704,582,228** | **59.406x** | **32.068s (`1.22 GiB/s`)** | **19.436s (`2.01 GiB/s`)** | **16/16 PASS** |

## SLPK v9 Architecture & Format Overview

`solpack` uses a two-stage pipeline: **domain-specific lossless columnar encoding (SLPK v9)** followed by **canonical section-aligned RFC 8878 multi-frame Zstd compression (CanonMF)**.

```text
Raw Solana jsonParsed (.json)
   │
   ▼  [1] 31-stripe parallel ReadAt streaming scan -> Flat-POD Arenas
   ▼  [2] 64-shard parallel Global Pubkey & Blockhash Dict + l2g remap
   ▼  [3] 12 deterministic columnar sections encoded in parallel (SLPK v9, no nested compression)
   ▼  [4] Section-aligned RFC 8878 frames -> memory-bounded parallel Zstd L15 lazy
   │
   ▼
Archive (.slpk.zst)
```

SLPK v9 stores 12 sections in canonical order:

| ID | Section | Description |
|---:|---|---|
| 1 | `framing` | Top-level JSON prefix/separators/suffix and raw lossless fallbacks |
| 2 | `block_headers` | Delta-coded block headers (`blockHeight`, `blockNumber`, `blockTime`, `parentSlot`) |
| 3 | `blockhashes` | Raw 32-byte unique blockhashes |
| 4 | `pubkey_dict` | Rev32Rice-sorted global pubkey dictionary + Top-16 PDA1 + explicit ATA derivation |
| 6 | `tx_meta_accounts` | Tx flags, account-key flags, LUT cache, static account keys, fee/CU/cost/RBH |
| 7 | `sol_balances` | Chronological stateful SOL balance delta stream |
| 8 | `token_balances` | Chronological stateful SPL token balance stream with exact Ryu `uiAmount` reconstruction |
| 9 | `parsed_instrs` | Instruction topology (with ATA4 folding), Top-13 parsed instruction schemas & generic JSON |
| 10 | `raw_instr_accounts` | `ProgramGID`-grouped raw instruction account lists (Const/AK0 + TupleDict) |
| 11 | `raw_instr_data` | Program-grouped raw instruction payloads (CB2 codebook + SpanDedup + VecUnroll + Greedy6 + SelBT) |
| 12 | `returndata_keyorder` | ReturnData & compact JSON key-order permutation streams |
| 5 | `signatures` | S4 nibble-packed signatures placed last to isolate high-entropy bytes |

## Prerequisites & Building

### Prerequisites

`solpack` statically links `libzstd` (v1.5.7) through `github.com/DataDog/zstd` via CGO, requiring **Go 1.27+** and a **C compiler (GCC)**:

- **Windows**: Install [MSYS2](https://www.msys2.org/) or MinGW-w64 (ensure `gcc` is in `PATH`) and build with `CGO_ENABLED=1`.
- **Linux (Ubuntu / Debian)**:
  ```bash
  sudo apt-get update && sudo apt-get install -y build-essential
  ```
- **macOS**:
  ```bash
  xcode-select --install
  ```

### Build from Source

```bash
git clone https://github.com/<your-username>/solpack.git
cd solpack

# Linux / macOS
CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o solpack ./cmd/solpack

# Windows (PowerShell)
$env:CGO_ENABLED="1"
go build -trimpath -ldflags="-s -w" -o solpack.exe ./cmd/solpack
```

Verify the build:

```bash
./solpack version
```

## CLI Usage

> Note: CLI interactive help and status messages are in Chinese. All flags and subcommands are standard ASCII.

`solpack` automatically detects logical CPUs and defaults `-threads` to half of logical cores (matching physical cores).

### Compress (Default Mode / `compress` / Alias `encode`)

```bash
# Compress a single file (writes alongside input as .slpk.zst with automatic XXH3-128 verification)
solpack -in ./Solana_476574000-476574999.json

# Recursively compress a directory to a target output directory using 16 threads
solpack compress -in ./raw_blocks -out ./archived_blocks -threads 16

# Delete source JSON files only after verification succeeds and atomic rename completes
solpack compress -in ./raw_blocks -out ./archived_blocks -verify=true -delete-source=true

# Non-recursive scan and force overwrite existing outputs
solpack compress -in ./raw_blocks -recursive=false -skip-existing=false
```

### Decompress (`decompress` / Alias `decode`)

```bash
# Decompress a single archive and print the restored file's XXH3-128 digest
solpack decompress -in ./Solana_476574000-476574999.slpk.zst -out ./restored.json -xxhash=true

# Recursively decompress a directory
solpack decode -in ./archived_blocks -out ./restored_blocks -threads 16
```

### Verify (`verify`)

```bash
# Verify archive integrity and byte-exact XXH3-128 parity against original JSON files
solpack verify -in ./archived_blocks -orig ./raw_blocks -threads 16

# Integrity-only check when original JSON is absent
solpack verify -in ./Solana_476574000-476574999.slpk.zst
```

### Benchmark (`bench`)

```bash
solpack bench -file ./Solana_476574000-476574999.json -workers 32
```

### Flags Reference

| Flag | Commands | Default | Description |
|---|---|---|---|
| `-in <path>` | `compress`, `decompress`, `verify` | required | Input file or directory |
| `-out <path>` | `compress`, `decompress` | alongside input | Output file or directory |
| `-orig <path>` | `verify` | auto-detect sibling `.json` | Original JSON file or directory for byte-exact check |
| `-file <path>` | `bench` | required | Input JSON file for benchmarking |
| `-threads N` | `compress`, `decompress`, `verify` | `max(NumCPU/2, 1)` | Total worker threads (capped at `max(NumCPU, 32)`) |
| `-jobs N` | `compress`, `decompress`, `verify` | `0` (auto) | Concurrent file jobs (`0` = memory-safe auto `totalThreads/4`) |
| `-long W` | `compress`, `bench` | `27` (128 MiB) | Zstd LDM `windowLog` (`0` disables; valid range `10..31`) |
| `-check` | `compress`, `verify`, `bench` | `true` | Write/require Zstd XXH64 frame checksums |
| `-verify` | `compress` | `true` | Auto-decompress and verify XXH3-128 byte parity after compress |
| `-delete-source` | `compress` | `false` | Delete source JSON after verified atomic write |
| `-recursive` | `compress`, `decompress`, `verify` | `true` | Recursively scan subdirectories |
| `-pattern` | `compress`, `decompress`, `verify` | `*.json` / `*.slpk.zst` | Filename glob when `-in` is a directory |
| `-skip-existing` | `compress`, `decompress` | `true` | Skip existing non-empty outputs |
| `-xxhash` | `decompress` | `false` | Print XXH3-128 digest of decompressed JSON |
| `-error-log` | `compress`, `decompress`, `verify` | `<out>/solpack_errors.jsonl` | JSONL error log path (created only on error) |
| `-failed-list` | `compress`, `decompress`, `verify` | `<logdir>/solpack_failed_files.txt` | Failed input paths list (`""` disables) |
| `-failed-dir` | `compress`, `verify` | `<logdir>/failed_cases` | Repro artifacts directory for mismatches (`""` disables) |

## Go SDK Usage

```go
package main

import (
	"log"
	"os"

	"solpack/pkg/solpack"
)

func main() {
	// 1. Stream-encode a JSON file into SLPK v9 without loading the full JSON into RAM
	slpkBin, err := solpack.EncodeFile("Solana_476574000-476574999.json", solpack.Options{Workers: 16})
	if err != nil {
		log.Fatal(err)
	}

	// 2. Compress using canonical RFC 8878 multi-frame Zstd (L15 lazy, --long=27, --check)
	archive, err := solpack.CompressSLPK(slpkBin, 16)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("Solana_476574000-476574999.slpk.zst", archive, 0o644); err != nil {
		log.Fatal(err)
	}

	// 3. Stream-decompress and reconstruct exact byte-for-byte JSON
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

## Testing & Verification

```bash
# Static analysis
CGO_ENABLED=1 go vet ./pkg/... ./internal/... ./cmd/...

# Full unit, adversarial & CLI test suite with race detector
CGO_ENABLED=1 go test -race -count=1 ./pkg/... ./internal/... ./cmd/...

# Standalone adversarial compliance harness
CGO_ENABLED=1 go run ./cmd/verify adversarial -workers 16
```

## License

Licensed under the [GNU General Public License v3.0 (GPL-3.0)](LICENSE).
