## Summary
Brief summary of the changes and motivation.

## Changes
- ...

## Verification
- [ ] `go vet ./pkg/... ./internal/... ./cmd/...` passes cleanly
- [ ] `go test -race -count=1 ./pkg/... ./internal/... ./cmd/...` passes with 0 data races
- [ ] Byte-for-byte lossless roundtrip (`XXH3-128` / `SHA-256`) and worker determinism (`W=32 == W=1`) verified
- [ ] RFC 8878 Zstd compliance preserved (`window <= 128 MiB`, XXH64 checksum enabled, no nested compression)
- [ ] Documentation updated (`README.md`, `README_EN.md`, `CHANGELOG.md`) if CLI or format behavior changed
