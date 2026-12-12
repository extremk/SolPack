<div align="center">

# solpack

**100% Byte-for-Byte Lossless Solana `jsonParsed` Block Archive Compressor & Converter (SLPK v11)**

[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)
[![Format](https://img.shields.io/badge/Format-SLPK%20v11%20%2B%20RFC%208878%20Zstd-2ea44f)](#slpk-v11-architecture--format-overview)

[简体中文](README.md) | English

</div>

---

`solpack` is a high-throughput, **100% byte-for-byte lossless** columnar archive compressor, legacy `.json.zst` converter, and Go library purpose-built for Solana `jsonParsed` block dumps (e.g. 1,000-block JSON arrays per file). By decomposing JSON blocks into 12 homogeneous columnar sections (**SLPK v11** container — v11 only, with no legacy version backward compatibility) and compressing them into standard RFC 8878 concatenated Zstd frames (`libzstd` v1.5.7, Level 15 `lazy`, `--long=23` (8 MiB window), `--check`), `solpack` achieves **48x–79x** compression on real mainnet data while reproducing the original JSON **byte-for-byte identically**.

## Key Highlights

- **100% Byte-Exact Lossless**: Preserves top-level framing/separators, arbitrary JSON key orders, float formatting (Ryu/Python `.0`/scientific notation), string escapes, epoch-boundary `numRewardPartitions`, full `uint64` token balances (including $10^{19}$), and falls back losslessly for non-standard blocks or transactions.
- **Extreme Compression Ratio & Low Memory**: Achieves **48x–79x** compression vs raw JSON (**3.8x–5.4x smaller** than legacy `.json.zst`, saving 74%–81% disk space). Default `--long=23` (8 MiB window) keeps multi-file parallel RSS low.
- **Streaming Archive Converter (`convert` / `repack`)**: Converts legacy `.json.zst` directly to `.slpk.zst` in a single streaming pass (zero temporary JSON on disk, zero full JSON heap buffer), with randomized file shuffling (`-shuffle=true`) enabled by default to surface edge cases across all epochs quickly.
- **Strict RFC 8878 Vanilla Zstd Output**: Zero nested compression. Outputs standard concatenated Zstd frames (default window ≤ 8 MiB, XXH64 frame checksums enabled) readable by any standard `zstd` decoder or `DataDog/zstd`.
- **Bit-Deterministic Across Worker Counts**: Produces **bit-identical** `.slpk.zst` archives regardless of concurrency (`W=32 == W=1`).
- **Production-Safe Verification & Diagnostics**:
  - Automatic post-compress/post-convert **SIMD XXH3-128** (AVX-512 / AVX2 / SSE2 / NEON) byte-exact verification (`-verify=true`).
  - Atomic temporary writes (`.tmp` -> verify -> rename) with zero partial artifacts left on failure.
  - Structured diagnostics created only when triggered: `solpack_errors.jsonl`, `solpack_failed_files.txt`, failing block repros in `failed_cases/`, and `solpack_fallbacks.jsonl` for fallback research.

## SLPK v11 Architecture & Format Overview

> **Versioning Policy**: `solpack` exclusively implements **`FormatVersion = 11`** (`InspectSections` strictly rejects any version other than `11`). No legacy format implementations are retained.

`solpack` uses a two-stage pipeline: **domain-specific lossless columnar encoding (SLPK v11)** followed by **canonical section-aligned RFC 8878 multi-frame Zstd compression (CanonMF)**.

```text
Raw Solana jsonParsed (.json or legacy .json.zst)
   │
   ▼  [1] Streaming scan (31-stripe ReadAt or batched reader) -> Flat-POD Arenas
   ▼  [2] 64-shard parallel Global Pubkey & Blockhash Dict (strict acyclic Base -> PDA1 -> ATA layering)
   ▼  [3] 12 deterministic columnar sections encoded in parallel (SLPK v11, no nested compression)
   ▼  [4] Section-aligned RFC 8878 frames -> memory-bounded parallel Zstd L15 lazy (--long=23 --check)
   │
   ▼
Archive (.slpk.zst)
```

SLPK v11 stores 12 sections in canonical order:

| ID | Section | Description |
|---:|---|---|
| 1 | `framing` | Top-level JSON prefix/separators/suffix and raw lossless fallbacks |
| 2 | `block_headers` | Delta-coded block headers (`blockHeight`, `blockNumber`, `blockTime`, `parentSlot`, optional epoch-boundary `numRewardPartitions` + key position) |
| 3 | `blockhashes` | Raw 32-byte unique blockhashes |
| 4 | `pubkey_dict` | Rev32Rice-sorted global pubkey dictionary + Top-16 PDA1 + explicit ATA (strict acyclic `Base -> PDA1 -> ATA`) |
| 6 | `tx_meta_accounts` | Tx flags, account-key flags, LUT cache, static account keys, fee/CU/cost/RBH |
| 7 | `sol_balances` | Chronological stateful SOL balance delta stream |
| 8 | `token_balances` | Chronological stateful SPL token balance stream (full `uint64` up to $10^{19}$ + exact Ryu `uiAmount` reconstruction) |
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

### Convert Legacy Archives (`convert` / Alias `repack`)

```bash
# Convert legacy .json.zst directory to SLPK v11 .slpk.zst using 32 threads, shuffled order, and strict XXH3-128 verification
solpack convert -in ./legacy_json_zst -out ./solpack_v11 -threads 32 -shuffle=true -verify=true -check=true
```

### Compress (`compress` / Default Mode / Alias `encode`)

```bash
solpack -in ./Solana_476574000-476574999.json
solpack compress -in ./raw_blocks -out ./archived_blocks -threads 16
```

### Decompress (`decompress` / Alias `decode`)

```bash
solpack decompress -in ./Solana_476574000-476574999.slpk.zst -out ./restored.json -xxhash=true
solpack decode -in ./archived_blocks -out ./restored_blocks -threads 16
```

### Verify (`verify`)

```bash
# Verify SLPK v11 archives against raw .json or legacy .json.zst originals
solpack verify -in ./solpack_v11 -orig ./legacy_json_zst -threads 32

# Integrity-only check when original files are absent
solpack verify -in ./Solana_476574000-476574999.slpk.zst
```

### Benchmark (`bench`)

```bash
solpack bench -file ./Solana_476574000-476574999.json -workers 32
```

### Flags Reference

| Flag | Commands | Default | Description |
|---|---|---|---|
| `-in <path>` | `convert`, `compress`, `decompress`, `verify` | required | Input file or directory |
| `-out <path>` | `convert`, `compress`, `decompress` | alongside input | Output file or directory |
| `-orig <path>` | `verify` | auto-detect sibling `.json` / `.json.zst` | Original JSON or `.json.zst` file/directory for byte-exact check |
| `-file <path>` | `bench` | required | Input JSON file for benchmarking |
| `-threads N` | `convert`, `compress`, `decompress`, `verify` | `max(NumCPU/2, 1)` | Total worker threads (capped at `max(NumCPU, 32)`) |
| `-jobs N` | `convert`, `compress`, `decompress`, `verify` | `0` (auto) | Concurrent file jobs (`0` = memory-safe auto `totalThreads/4`) |
| `-shuffle` | `convert` | `true` | Shuffle all discovered files randomly before processing |
| `-seed N` | `convert` | `0` (auto) | Shuffle PRNG seed (`0` generates a fresh random seed) |
| `-long W` | `convert`, `compress`, `bench` | `23` (8 MiB) | Zstd LDM `windowLog` (`0` disables; valid range `10..31`) |
| `-check` | `convert`, `compress`, `verify`, `bench` | `true` | Write/require Zstd XXH64 frame checksums |
| `-verify` | `convert`, `compress` | `true` | Auto-decompress and verify XXH3-128 byte parity before atomic commit |
| `-delete-source` | `convert`, `compress` | `false` | Delete source file after verified atomic write |
| `-recursive` | `convert`, `compress`, `decompress`, `verify` | `true` | Recursively scan subdirectories |
| `-pattern` | `convert`, `compress`, `decompress`, `verify` | `*.json.zst` / `*.json` / `*.slpk.zst` | Filename glob when `-in` is a directory |
| `-skip-existing` | `convert`, `compress`, `decompress` | `true` | Skip existing non-empty outputs (resume-friendly) |
| `-xxhash` | `decompress` | `false` | Print XXH3-128 digest of decompressed JSON |
| `-error-log` | `convert`, `compress`, `decompress`, `verify` | `<out>/solpack_errors.jsonl` | JSONL error log path (created only on error) |
| `-failed-list` | `convert`, `compress`, `decompress`, `verify` | `<logdir>/solpack_failed_files.txt` | Failed input paths list (`""` disables) |
| `-failed-dir` | `convert`, `compress`, `verify` | `<logdir>/failed_cases` | Repro artifacts directory for mismatches (`""` disables) |
| `-fallback-log` | `convert` | `<logdir>/solpack_fallbacks.jsonl` | Fallback research JSONL log (`""` disables) |

## Go SDK Usage

```go
package main

import (
	"log"
	"os"

	"solpack/pkg/solpack"
)

func main() {
	// 1. Stream-encode a JSON file into SLPK v11 without loading the full JSON into RAM
	slpkBin, err := solpack.EncodeFile("Solana_476574000-476574999.json", solpack.Options{Workers: 16})
	if err != nil {
		log.Fatal(err)
	}

	// 2. Compress using canonical RFC 8878 multi-frame Zstd (L15 lazy, --long=23, --check)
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
