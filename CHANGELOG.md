# Changelog

All notable changes to `solpack` are documented in this file.

## [v11.0.0] - 2026-12-05

### Highlights — SLPK v11 (Sole Supported Format, No Legacy Backward Compatibility)
- **SLPK v11 Columnar Container (`FormatVersion = 11`)**:
  - 12 canonical chronological sections (`framing`, `block_headers`, `blockhashes`, `pubkey_dict`, `tx_meta_accounts`, `sol_balances`, `token_balances`, `parsed_instrs`, `raw_instr_accounts`, `raw_instr_data`, `returndata_keyorder`, `signatures`) with zero nested compression.
  - Strict acyclic `Base -> PDA1 -> ATA` pubkey dictionary layering: keys referenced as PDA1 seeds are locked in Layer 0 `Base` (never promoted to Layer 2 `ATA`), with runtime invariant checks preventing unresolved GIDs.
  - Native block-header encoding of Solana epoch-boundary `"numRewardPartitions"` (preserving arbitrary 8-key ordering with zero fallback).
  - Complete `uint64` powers-of-10 support in `HybridU64` (`decPows[0..19]`, including $10^{19}$).
  - Strict RFC 8878 vanilla Zstd output (`libzstd` 1.5.7, L15 `lazy`, default `--long=23` ≤ 8 MiB window for lower multi-file RSS, `--check` XXH64 frame checksums).
  - Guaranteed bit-deterministic encoding and compression across all worker counts (`W=32 == W=1`).
- **Streaming Legacy Archive Converter (`solpack convert` / `repack`)**:
  - Single-pass streaming `.json.zst` -> `.slpk.zst` conversion with zero temporary JSON on disk and batched streaming arena parsing (`EncodeReader`).
  - Default randomized file order (`-shuffle=true`, `-seed`) to expose anomalies rapidly across large multi-epoch datasets.
  - Mandatory-by-default post-conversion disk-readback verification (`-verify=true`): checks Zstd XXH64 frame headers, parallel & streaming `DataDog/zstd` compatibility, and exact SIMD `XXH3-128` + byte-length equality against original JSON.
  - Transparent `.json.zst` support in `solpack verify -orig` and streaming mismatch diff diagnostics (`solpack_errors.jsonl`, `solpack_failed_files.txt`, `failed_cases/`), plus dedicated `solpack_fallbacks.jsonl` research logging.
- **Repository Cleanup**:
  - Removed all stale legacy format labels, baseline v4/v5/v8/v9 references, and outdated `--long=27` documentation so SLPK v11 is the sole reference across code, tests, and docs.
