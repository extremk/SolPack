# Contributing to solpack

Thank you for your interest in contributing to `solpack`!

## Development Prerequisites

`solpack` uses CGO to link `libzstd` via `github.com/DataDog/zstd`. Make sure your local environment has:

- **Go** matching `go.mod` (`1.27+`)
- **C compiler (GCC)**:
  - **Windows**: MSYS2 / MinGW-w64 with `gcc` in `PATH`
  - **Linux**: `build-essential` (`gcc`, `libc6-dev`)
  - **macOS**: Xcode Command Line Tools (`xcode-select --install`)
- `CGO_ENABLED=1`

## Non-Negotiable Design Invariants

Every change to `pkg/solpack` or `internal/zstdwrap` must uphold these invariants:

1. **100% Byte-for-Byte Lossless**: Decoded JSON must match input JSON byte-for-byte (`XXH3-128` / `SHA-256`), including whitespace, key order, float representation, escapes, and fallback cases.
2. **Worker Determinism**: `Encode` / `EncodeFile` / `CompressSLPK` must produce bit-identical bytes for `Workers=1` and `Workers=32`.
3. **Strict RFC 8878 Zstd Compliance**:
   - No nested compression (gzip/zlib/zstd/lz4/snappy/brotli) inside SLPK sections.
   - Standard Zstd frames with window size `<= 128 MiB` (`--long=27`) and XXH64 checksum enabled (`--check`).
   - Full decode parity with `github.com/DataDog/zstd` (`DecompressInto` and `NewReader`).

## Running Checks & Tests

```bash
# Static analysis
CGO_ENABLED=1 go vet ./pkg/... ./internal/... ./cmd/...

# Full test suite with race detector
CGO_ENABLED=1 go test -race -count=1 ./pkg/... ./internal/... ./cmd/...

# Optional: run real-dataset 3-block audit test locally
SOLPACK_DATASET_PATH=/path/to/Solana_blocks.json CGO_ENABLED=1 go test -v -run TestRealDataset ./cmd/verify/...

# Standalone adversarial compliance suite
CGO_ENABLED=1 go run ./cmd/verify adversarial -workers 16
```

## Pull Request Checklist

- Keep PRs focused and well-scoped.
- Add or update unit/adversarial tests for any parser, section codec, or CLI behavior change.
- Ensure `go vet` and `go test -race -count=1 ./pkg/... ./internal/... ./cmd/...` pass cleanly.
- Avoid committing compiled binaries, datasets, `.slpk.zst` files, or local machine paths.
- Update `README.md`, `README_EN.md`, and `CHANGELOG.md` when user-facing behavior or format details change.

## License

By contributing, you agree that your contributions will be licensed under the project's [GPL-3.0 License](LICENSE).
