---
name: Bug Report
about: Report a compression/decompression bug, verification mismatch, or crash
title: "[Bug] "
labels: bug
---

## Summary
Describe the bug clearly and concisely.

## Environment
- OS & Architecture: (e.g., Windows 11 x86_64 / Ubuntu 24.04 x86_64)
- Go version: (`go version`)
- C compiler version: (`gcc --version`)
- `solpack version` output:
  ```text
  paste output here
  ```

## Command & Reproduction Steps
```bash
solpack ...
```

## Error Log / Repro Artifacts
If a roundtrip verification mismatch occurred, please attach the relevant JSONL entry from `solpack_errors.jsonl` and (if shareable) the minimal failing block JSON saved in `failed_cases/`.

## Expected Behavior
What you expected to happen.

## Actual Behavior
What happened instead (include stdout/stderr logs).
