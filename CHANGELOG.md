# Changelog

All notable changes to `solpack` are documented in this file.

## [v9.0.0] - 2026-12-03

### Highlights — SLPK v9 Format & Performance Overhaul
- **SLPK v9 Columnar Container (`FormatVersion = 9`)**:
  - 12 canonical chronological sections (`framing`, `block_headers`, `blockhashes`, `pubkey_dict`, `tx_meta_accounts`, `sol_balances`, `token_balances`, `parsed_instrs`, `raw_instr_accounts`, `raw_instr_data`, `returndata_keyorder`, `signatures`) with zero nested compression.
  - Strict RFC 8878 vanilla Zstd output (`libzstd` 1.5.7, L15 `lazy`, `--long=27` ≤ 128 MiB window, `--check` XXH64 frame checksums).
  - Guaranteed bit-deterministic encoding and compression across all worker counts (`W=32 == W=1`).
- **Canonical Streaming Multi-Frame Writer (`CompressSLPKToWriter`)**:
  - CLI streaming output now emits bit-identical canonical RFC 8878 multi-frame streams matching `CompressSLPK`, eliminating the previous streaming size overhead (`-131,643 B` and **2.81x faster** on the 1.45 GiB benchmark).
- **Major Speed, CPU & Memory Gains vs SLPK v8 Baseline** (`Solana_476574000-476574999.json`, `W=32`):
  - **Compression ratio**: `31,619,548 B` (`48.182x`) → **`31,539,347 B` (`48.305x`)** (`-80,201 B`, **5.33x smaller** than raw `zstd -15`).
  - **Encode (`EncodeFile + CanonMF`)**: `2.002s` → **`1.275s`** (**1.57x faster**, `-43.2%` CPU, Peak RSS `1,932 MiB` → **`1,567 MiB`**).
  - **Decode (`DecompPar + DecodeToWriter`)**: `1.481s` → **`854ms`** (**1.73x faster**, `-24.8%` CPU, `-53.6%` mallocs, Peak RSS `941 MiB` → **`834 MiB`**).
  - **Full 16-file mainnet corpus (41.86 GB / 38.98 GiB)**: Compressed to **704.58 MB** (**59.406x** avg), **16/16 byte-exact XXH3-128 PASS**, **1.22 GiB/s** encode+zstd, **2.01 GiB/s** decode.
- **Production CLI & Verification**:
  - Batch `compress` / `decompress` / `verify` / `bench` / `version` CLI with memory-safe auto `-threads` / `-jobs` scheduling.
  - SIMD-accelerated `XXH3-128` verification (`AVX-512+AVX2`, `AVX2`, `SSE2`, `NEON`, scalar), atomic `.tmp` writes, JSONL error logging, and automatic failing-block repro extraction.
  - Cross-platform `cmd/verify` RSS sampling (Windows, Linux, and other platforms) and GitHub Actions CI/Release automation.
