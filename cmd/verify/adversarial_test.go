package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

func TestCorpusValidJSON(t *testing.T) {
	corpus := BuildAdversarialCorpus()
	for _, tc := range corpus {
		if !json.Valid(tc.RawJSON) {
			t.Errorf("adversarial case %q is NOT valid JSON:\n%s", tc.Name, string(tc.RawJSON))
		}
	}
}

func TestAdversarialGeneralityCorpus(t *testing.T) {
	corpus := BuildAdversarialCorpus()
	workerCounts := []int{1, 8, 32}

	for _, tc := range corpus {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			var refBin []byte
			for _, w := range workerCounts {
				bin, err := solpack.Encode(tc.RawJSON, solpack.Options{Workers: w})
				if err != nil {
					t.Fatalf("Encode(W=%d) failed: %v", w, err)
				}
				if refBin == nil {
					refBin = bin
				} else if !bytes.Equal(refBin, bin) {
					t.Fatalf("non-deterministic SLPK binary between W=1 (%d B) and W=%d (%d B) at offset %d",
						len(refBin), w, len(bin), FirstDiff(refBin, bin))
				}

				ci, err := solpack.InspectSections(bin)
				if err != nil {
					t.Fatalf("InspectSections(W=%d) failed: %v", w, err)
				}
				if findings := ScanSectionsForNestedCompression(ci); len(findings) > 0 {
					t.Fatalf("nested compressor magic detected: %+v", findings)
				}

				zst, err := zstdwrap.CompressLazy15(nil, bin)
				if err != nil {
					t.Fatalf("CompressLazy15(W=%d) failed: %v", w, err)
				}
				sa, err := AuditZstdStream(zst)
				if err != nil {
					t.Fatalf("AuditZstdStream failed: %v", err)
				}
				if !sa.AllWindowCompliant {
					t.Fatalf("zstd stream maxWindow %d > %d MiB", sa.MaxWindowSize, MaxAllowedWindowBytes>>20)
				}
				if !sa.AllHaveChecksum {
					t.Fatalf("zstd stream missing XXH64 checksum")
				}

				binA, err := zstdwrap.Decompress(nil, zst)
				if err != nil {
					t.Fatalf("Decompress failed: %v", err)
				}
				binB, err := DecompressViaDataDogStream(zst)
				if err != nil {
					t.Fatalf("DataDog NewReader stream decompress failed: %v", err)
				}
				if !bytes.Equal(binA, bin) || !bytes.Equal(binB, bin) {
					t.Fatalf("decompressed SLPK binary mismatch")
				}

				dec, err := solpack.Decode(binA, solpack.Options{Workers: w})
				if err != nil {
					t.Fatalf("Decode(W=%d) failed: %v", w, err)
				}
				if !bytes.Equal(tc.RawJSON, dec) {
					diffAt := FirstDiff(tc.RawJSON, dec)
					lo := diffAt - 40
					if lo < 0 {
						lo = 0
					}
					hiR := diffAt + 60
					if hiR > len(tc.RawJSON) {
						hiR = len(tc.RawJSON)
					}
					hiD := diffAt + 60
					if hiD > len(dec) {
						hiD = len(dec)
					}
					t.Fatalf("byte-exact roundtrip mismatch (W=%d) len %d vs %d at offset %d\nwant: %q\ngot:  %q",
						w, len(tc.RawJSON), len(dec), diffAt, tc.RawJSON[lo:hiR], dec[lo:hiD])
				}

				// Also test full solpack.Compress & CanonMF CompressSLPKToWriter -> AuditZstdStream -> DataDog NewReader & solpack.Decompress
				compArchive, err := solpack.Compress(tc.RawJSON, solpack.Options{Workers: w}, zstdwrap.DefaultLazy15Config())
				if err != nil {
					t.Fatalf("solpack.Compress(W=%d) failed: %v", w, err)
				}
				var canonBuf bytes.Buffer
				if _, err := solpack.CompressSLPKToWriter(&canonBuf, bin, solpack.DefaultStreamZstdConfig(w, zstdwrap.DefaultWindowLog, true)); err != nil {
					t.Fatalf("solpack.CompressSLPKToWriter(W=%d) failed: %v", w, err)
				}
				for label, arc := range map[string][]byte{"Compress": compArchive, "CompressSLPKToWriter": canonBuf.Bytes()} {
					compAudit, err := AuditZstdStream(arc)
					if err != nil {
						t.Fatalf("AuditZstdStream(%s, W=%d) failed: %v", label, w, err)
					}
					if !compAudit.AllWindowCompliant || !compAudit.AllHaveChecksum {
						t.Fatalf("%s(W=%d) non-compliant: maxWin=%d checksum=%v", label, w, compAudit.MaxWindowSize, compAudit.AllHaveChecksum)
					}
					if _, err := DecompressViaDataDogStream(arc); err != nil {
						t.Fatalf("DataDog NewReader on %s(W=%d) failed: %v", label, w, err)
					}
					dec2, err := solpack.Decompress(arc, solpack.Options{Workers: w})
					if err != nil {
						t.Fatalf("solpack.Decompress(%s, W=%d) failed: %v", label, w, err)
					}
					if !bytes.Equal(tc.RawJSON, dec2) {
						t.Fatalf("%s->Decompress mismatch (W=%d) at offset %d", label, w, FirstDiff(tc.RawJSON, dec2))
					}
				}
			}
			t.Logf("PASS %s: raw=%d B -> slpk=%d B (deterministic W=1/8/32)", tc.Name, len(tc.RawJSON), len(refBin))
		})
	}
}

func TestZstdFrameHeaderWindowCompliance(t *testing.T) {
	// Create a 6 MiB repetitive buffer and verify AuditZstdStream confirms:
	// 1. Default L15 lazy (--long=23, --check) has HasChecksum=true and window <= 8 MiB.
	// 2. Streaming CompressStream encodes exact 8 MiB window (1 << 23) and HasChecksum=true.
	// 3. Concatenated frames are walked cleanly with checksums intact.
	// 4. Forged >8 MiB window descriptor (256 MiB) and skippable frames are flagged non-compliant.
	buf := bytes.Repeat([]byte(`{"blockNumber":443666000,"fee":5000,"status":{"Ok":null}}`), 115000)
	zst, err := zstdwrap.CompressLazy15(nil, buf)
	if err != nil {
		t.Fatalf("CompressLazy15 failed: %v", err)
	}
	sa, err := AuditZstdStream(zst)
	if err != nil {
		t.Fatalf("AuditZstdStream failed: %v", err)
	}
	t.Logf("6 MiB payload L15 lazy --long=%d --check audit: frames=%d maxWin=%d checksum=%v frame0=%+v",
		zstdwrap.DefaultWindowLog, sa.FrameCount, sa.MaxWindowSize, sa.AllHaveChecksum, sa.Frames[0])
	if sa.FrameCount != 1 || !sa.AllWindowCompliant || !sa.AllHaveChecksum || sa.MaxWindowSize > MaxAllowedWindowBytes {
		t.Fatalf("expected 1 compliant frame with checksum and window <= %d MiB, got %+v", MaxAllowedWindowBytes>>20, sa)
	}

	// Streaming without pledged size explicitly encodes windowLog=23 (8 MiB) in Window_Descriptor
	var streamBuf bytes.Buffer
	if _, err := zstdwrap.CompressStream(&streamBuf, bytes.NewReader(buf[:256*1024]), zstdwrap.DefaultLazy15Config()); err != nil {
		t.Fatalf("CompressStream failed: %v", err)
	}
	zstStream := streamBuf.Bytes()
	saStream, err := AuditZstdStream(zstStream)
	if err != nil {
		t.Fatalf("AuditZstdStream(stream) failed: %v", err)
	}
	if saStream.FrameCount != 1 || saStream.MaxWindowSize != MaxAllowedWindowBytes || !saStream.AllWindowCompliant || !saStream.AllHaveChecksum {
		t.Fatalf("expected streaming --long=%d frame with exact %d MiB window and checksum, got %+v", zstdwrap.DefaultWindowLog, MaxAllowedWindowBytes>>20, saStream)
	}

	// Concatenated 2-frame stream: frame0 (6 MiB compressed) + frame1 (empty frame)
	zstEmpty, err := zstdwrap.CompressLazy15(nil, nil)
	if err != nil {
		t.Fatalf("CompressLazy15(empty) failed: %v", err)
	}
	concat := append(append([]byte(nil), zst...), zstEmpty...)
	sa2, err := AuditZstdStream(concat)
	if err != nil {
		t.Fatalf("AuditZstdStream(concat) failed: %v", err)
	}
	if sa2.FrameCount != 2 || !sa2.AllWindowCompliant || !sa2.AllHaveChecksum || sa2.TotalContentSize != uint64(len(buf)) {
		t.Fatalf("unexpected concat stream audit: %+v", sa2)
	}

	// Forged 256 MiB window descriptor (wd = (28-10)<<3 = 18<<3 -> 256 MiB) must be flagged non-compliant
	forged := append([]byte(nil), zstStream...)
	if saStream.Frames[0].SingleSegment {
		t.Fatalf("expected streaming frame without pledged size to have SingleSegment=false")
	}
	forged[5] = 18 << 3 // 2^(10+18) = 256 MiB > 8 MiB
	saBad, err := AuditZstdStream(forged)
	if err != nil {
		t.Fatalf("unexpected parse err on forged window frame: %v", err)
	}
	if saBad.AllWindowCompliant {
		t.Fatalf("expected forged 256 MiB window to fail compliance, got %+v", saBad)
	}

	// Skippable frame appended must be rejected
	skippable := []byte{0x50, 0x2A, 0x4D, 0x18, 0x00, 0x00, 0x00, 0x00}
	if _, err := AuditZstdStream(append(append([]byte(nil), zst...), skippable...)); err == nil {
		t.Fatalf("expected skippable frame to be rejected by AuditZstdStream")
	}
}

func TestRealDatasetFirst3BlocksSliceAudit(t *testing.T) {
	datasetPath := os.Getenv("SOLPACK_DATASET_PATH")
	if datasetPath == "" {
		datasetPath = CanonicalDatasetPath
	}
	if datasetPath == "" {
		t.Skip("SOLPACK_DATASET_PATH not set; skipping local real-dataset test")
	}
	f, err := os.Open(datasetPath)
	if err != nil {
		t.Skipf("canonical dataset not present: %v", err)
	}
	defer f.Close()

	// Read first 16 MiB to cleanly extract the first 3 complete blocks (works for both single-line and multi-line JSON)
	chunk := make([]byte, 16<<20)
	n, err := f.Read(chunk)
	if err != nil && n == 0 {
		t.Fatalf("read dataset head: %v", err)
	}
	chunk = chunk[:n]

	pos := 0
	found := 0
	lastEnd := 0
	for found < 3 && pos < len(chunk) {
		for pos < len(chunk) && chunk[pos] != '{' {
			pos++
		}
		if pos >= len(chunk) {
			break
		}
		pos++
		depth := 1
		for pos < len(chunk) && depth > 0 {
			c := chunk[pos]
			if c == '"' {
				pos++
				for pos < len(chunk) {
					sc := chunk[pos]
					if sc == '\\' {
						pos += 2
						continue
					}
					if sc == '"' {
						pos++
						break
					}
					pos++
				}
				continue
			}
			if c == '{' {
				depth++
			} else if c == '}' {
				depth--
			}
			pos++
		}
		if depth == 0 {
			found++
			lastEnd = pos
		}
	}
	if found < 3 {
		t.Fatalf("could not find 3 complete blocks in first 16 MiB (found %d)", found)
	}
	sliceJSON := make([]byte, 0, lastEnd+1)
	sliceJSON = append(sliceJSON, chunk[:lastEnd]...)
	sliceJSON = append(sliceJSON, ']')

	rep, err := AuditEndToEnd(sliceJSON, nil, 32, true)
	if err != nil {
		t.Fatalf("AuditEndToEnd on first 3 real blocks failed: %v", err)
	}
	t.Logf("First 3 real blocks (%d B): slpk=%d B -> zstd-L15-lazy-ST=%d B (%.2fx), det=%v, lossless=%v",
		rep.RawJSONBytes, rep.SLPKBinaryBytes, rep.RecompSTBytes,
		float64(rep.RawJSONBytes)/float64(rep.RecompSTBytes), rep.DeterminismExact, rep.LosslessExactMatch)
}
