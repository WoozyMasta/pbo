// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

const (
	// benchDefaultEntries is the entry count used by standard archive benchmarks.
	benchDefaultEntries = 128
	// benchLargeIndexEntries exceeds the small-index lookup threshold.
	benchLargeIndexEntries = 52536
	// benchManySmallEntries measures extraction with many small files.
	benchManySmallEntries = 4096
)

var (
	// benchListSink prevents compiler elimination in list benchmark loops.
	benchListSink int
	// benchLookupSink prevents compiler elimination in lookup benchmark loops.
	benchLookupSink uint32
)

// countingReaderAt records exact ReaderAt calls for structural benchmarks.
type countingReaderAt struct {
	io.ReaderAt       // Source archive reader.
	calls       int64 // Number of delegated ReadAt calls.
	bytesRead   int64 // Number of bytes returned by delegated ReadAt calls.
}

// countingWriterAt records exact WriteAt calls and updates the benchmark buffer.
type countingWriterAt struct {
	data  []byte // Mutable archive bytes used by the in-place transform.
	calls int64  // Number of delegated WriteAt calls.
}

// seekBuffer is a minimal in-memory WriteSeeker for benchmarks
// that need Seek(0, SeekCurrent) to return the current write position.
//
// It does NOT implement WriteAt, so it exercises the Seek+Write fallback path in Pack.
type seekBuffer struct {
	buf []byte
	pos int
}

// BenchmarkOpenParse measures opening and parsing an archive with a typical index.
func BenchmarkOpenParse(b *testing.B) {
	path := createBenchPBO(b, benchDefaultEntries)

	b.ReportAllocs()

	for b.Loop() {
		r, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}

		_ = r.Entries()
		_ = r.Close()
	}
}

// BenchmarkOpenParseLargeIndex measures opening an archive with a large index.
func BenchmarkOpenParseLargeIndex(b *testing.B) {
	path := createBenchLargeIndexPBO(b)

	b.ReportAllocs()

	for b.Loop() {
		r, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}

		if len(r.Entries()) == 0 {
			b.Fatal("empty entries")
		}

		_ = r.Close()
	}
}

// BenchmarkOpenParseLargePayloadFewEntries measures opening a sparse 32 MiB archive with one entry.
func BenchmarkOpenParseLargePayloadFewEntries(b *testing.B) {
	path := createBenchLargePayloadPBO(b, 32<<20)

	b.ReportAllocs()

	for b.Loop() {
		r, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}

		if len(r.Entries()) != 1 {
			b.Fatalf("len(entries)=%d, want 1", len(r.Entries()))
		}

		_ = r.Close()
	}
}

// BenchmarkHeaderParsing measures metadata-only and full parsing on a game archive.
func BenchmarkHeaderParsing(b *testing.B) {
	data, err := os.ReadFile(filepath.Join("testdata", "dayz", "filebank", "source.pbo"))
	if err != nil {
		b.Fatal(err)
	}

	for _, mode := range []string{"metadata", "reader"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()

			var calls, bytesRead int64

			for b.Loop() {
				ra := &countingReaderAt{ReaderAt: bytes.NewReader(data)}
				if mode == "metadata" {
					_, err = ReadMetadataFromReaderAt(ra, int64(len(data)), ReaderLimits{})
				} else {
					var reader *Reader

					reader, err = NewReaderFromReaderAt(ra, int64(len(data)))

					if reader != nil {
						_ = reader.Close()
					}
				}

				if err != nil {
					b.Fatal(err)
				}

				calls = ra.calls
				bytesRead = ra.bytesRead
			}

			b.ReportMetric(float64(calls), "readat/op")
			b.ReportMetric(float64(bytesRead), "readbytes/op")
		})
	}
}

// BenchmarkMetadataHeaderBufferSizes compares bounded metadata scan buffer sizes.
func BenchmarkMetadataHeaderBufferSizes(b *testing.B) {
	data, err := os.ReadFile(filepath.Join("testdata", "dayz", "filebank", "source.pbo"))
	if err != nil {
		b.Fatal(err)
	}

	for _, size := range []int{512, 1024, 2048, 4096} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			b.ReportAllocs()

			ra := &countingReaderAt{ReaderAt: bytes.NewReader(data)}
			br := bufio.NewReaderSize(io.NewSectionReader(ra, 0, int64(len(data))), size)

			var calls, bytesRead int64

			for b.Loop() {
				ra.calls = 0
				ra.bytesRead = 0
				br.Reset(io.NewSectionReader(ra, 0, int64(len(data))))

				if _, _, err := scanHeaderSectionBuffered(
					br, int64(len(data)), ReaderLimits{}, func(string, string) {},
				); err != nil {
					b.Fatal(err)
				}

				calls = ra.calls
				bytesRead = ra.bytesRead
			}

			b.ReportMetric(float64(calls), "readat/op")
			b.ReportMetric(float64(bytesRead), "readbytes/op")
		})
	}
}

// BenchmarkExtract measures archive extraction with raw entry names.
func BenchmarkExtract(b *testing.B) {
	benchmarkExtractWithSanitize(b, false)
}

// BenchmarkExtractSanitize measures extraction while sanitizing entry paths.
func BenchmarkExtractSanitize(b *testing.B) {
	benchmarkExtractWithSanitize(b, true)
}

// BenchmarkExtractManySmall measures parallel extraction of many small entries.
func BenchmarkExtractManySmall(b *testing.B) {
	path := createBenchPBO(b, benchManySmallEntries)

	r, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}

	defer func() { _ = r.Close() }()

	dir := b.TempDir()
	opts := ExtractOptions{MaxWorkers: 4}

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("run%d", i))
		if err := r.Extract(context.Background(), out, opts); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEntriesCopyLargeIndex measures copying entries from a large index.
func BenchmarkEntriesCopyLargeIndex(b *testing.B) {
	path := createBenchLargeIndexPBO(b)

	r, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}

	defer func() { _ = r.Close() }()

	if len(r.entries) == 0 {
		b.Fatal("empty entries")
	}

	b.ReportAllocs()

	for b.Loop() {
		entries := r.Entries()
		if len(entries) == 0 {
			b.Fatal("empty entries")
		}

		benchListSink = len(entries)
	}
}

// BenchmarkLookupEntryLinearLargeIndex measures linear path lookup in a large index.
func BenchmarkLookupEntryLinearLargeIndex(b *testing.B) {
	path := createBenchLargeIndexPBO(b)

	r, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}

	defer func() { _ = r.Close() }()

	names := benchmarkLookupNames(r.entries)
	if len(names) == 0 {
		b.Fatal("empty lookup names")
	}

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		name := names[i%len(names)]
		info := linearFindEntryByName(r.entries, name)

		if info == nil {
			b.Fatalf("entry not found: %s", name)
		}

		benchLookupSink = info.Offset
	}
}

// BenchmarkLookupEntryIndexedLargeIndex measures indexed path lookup in a large index.
func BenchmarkLookupEntryIndexedLargeIndex(b *testing.B) {
	path := createBenchLargeIndexPBO(b)

	r, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}

	defer func() { _ = r.Close() }()

	names := benchmarkLookupNames(r.entries)
	if len(names) == 0 {
		b.Fatal("empty lookup names")
	}

	// Build index once outside benchmark loop.
	_ = r.findEntryByName(names[0])

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		name := names[i%len(names)]
		info := r.findEntryByName(name)

		if info == nil {
			b.Fatalf("entry not found: %s", name)
		}

		benchLookupSink = info.Offset
	}
}

// BenchmarkComputeHashSetLargeIndex measures signature hash generation for a large archive.
func BenchmarkComputeHashSetLargeIndex(b *testing.B) {
	path := createBenchLargeIndexPBO(b)

	b.ReportAllocs()

	for b.Loop() {
		if _, err := ComputeHashSet(path, SignVersionV3, GameTypeDayZ); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPackNoCompress measures packing multiple entries without compression.
func BenchmarkPackNoCompress(b *testing.B) {
	payload := []byte("hello world")
	inputs := make([]Input, 20)

	for i := range inputs {
		inputs[i] = Input{
			Path: filepath.Join("dir", "file", fmt.Sprintf("f%d.txt", i)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(payload)), nil
			},
			SizeHint: int64(len(payload)),
		}
	}

	opts := PackOptions{}
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("out%d.pbo", i))

		f, err := os.Create(out)
		if err != nil {
			b.Fatal(err)
		}

		_, packErr := Pack(context.Background(), f, inputs, opts)
		closeErr := f.Close()

		if packErr != nil {
			b.Fatal(packErr)
		}

		if closeErr != nil {
			b.Fatal(closeErr)
		}
	}
}

// BenchmarkPackWithCompress measures packing when all entries match compression rules.
func BenchmarkPackWithCompress(b *testing.B) {
	benchmarkPackWithCompressionRule(b, "*")
}

// BenchmarkPackWithCompressNoMatch measures packing when no entries match compression rules.
func BenchmarkPackWithCompressNoMatch(b *testing.B) {
	benchmarkPackWithCompressionRule(b, "*.paa")
}

// BenchmarkPackWithCompressFalseLowSizeHint measures bounded raw fallback for an underestimated candidate.
func BenchmarkPackWithCompressFalseLowSizeHint(b *testing.B) {
	data := bytes.Repeat([]byte("x"), 32<<20)
	inputs := []Input{{
		Path: "data/large.dat",
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		},
		SizeHint: 1,
	}}
	opts := PackOptions{
		Compress:        true,
		CompressRules:   includeRules("*"),
		MinCompressSize: 1,
		MaxCompressSize: DefaultMaxCompressSize,
	}
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("false-low-%d.pbo", i))

		f, err := os.Create(out)
		if err != nil {
			b.Fatal(err)
		}

		_, packErr := Pack(context.Background(), f, inputs, opts)
		closeErr := f.Close()

		if packErr != nil {
			b.Fatal(packErr)
		}

		if closeErr != nil {
			b.Fatal(closeErr)
		}
	}
}

// BenchmarkPackAndHash measures packing an archive while computing its signature hashes.
func BenchmarkPackAndHash(b *testing.B) {
	data := bytes.Repeat([]byte("x"), 2000)
	inputs := make([]Input, 10)

	for i := range inputs {
		inputs[i] = Input{
			Path: filepath.Join("data", fmt.Sprintf("f%d.c", i)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(data)), nil
			},
			SizeHint: int64(len(data)),
		}
	}

	opts := PackOptions{Compress: true, CompressRules: includeRules("*.c")}
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("out%d.pbo", i))

		f, err := os.OpenFile(out, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			b.Fatal(err)
		}

		_, _, packErr := PackAndHash(
			context.Background(), f, inputs, opts, SignVersionV3, GameTypeDayZ,
		)
		closeErr := f.Close()

		if packErr != nil {
			b.Fatal(packErr)
		}

		if closeErr != nil {
			b.Fatal(closeErr)
		}
	}
}

// BenchmarkEditAdd measures adding one entry to an existing archive.
//
//nolint:dupl // Direct calls keep helper dispatch out of the measured editor operation.
func BenchmarkEditAdd(b *testing.B) {
	template := createBenchPBO(b, 128)
	dir := b.TempDir()
	addPayload := bytes.Repeat([]byte("add"), 2048)

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("edit-add-%d.pbo", i))
		if err := copyBenchFile(template, out); err != nil {
			b.Fatal(err)
		}

		editor, err := OpenEditor(out, EditOptions{
			PackOptions: PackOptions{
				Compress:        true,
				CompressRules:   includeRules("*.txt"),
				MinCompressSize: 1,
			},
			BackupKeep: 0,
		})
		if err != nil {
			b.Fatal(err)
		}

		err = editor.Add(Input{
			Path: "bench/new_added.txt",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(addPayload)), nil
			},
			SizeHint: int64(len(addPayload)),
		})
		if err != nil {
			b.Fatal(err)
		}

		if _, err := editor.Commit(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEditReplace measures replacing one entry in an existing archive.
//
//nolint:dupl // Direct calls keep helper dispatch out of the measured editor operation.
func BenchmarkEditReplace(b *testing.B) {
	template := createBenchPBO(b, 128)
	dir := b.TempDir()
	replacePayload := bytes.Repeat([]byte("replace"), 2048)

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("edit-replace-%d.pbo", i))
		if err := copyBenchFile(template, out); err != nil {
			b.Fatal(err)
		}

		editor, err := OpenEditor(out, EditOptions{
			PackOptions: PackOptions{
				Compress:        true,
				CompressRules:   includeRules("*.txt"),
				MinCompressSize: 1,
			},
			BackupKeep: 0,
		})
		if err != nil {
			b.Fatal(err)
		}

		err = editor.Replace(Input{
			Path: "e/f0.txt",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(replacePayload)), nil
			},
			SizeHint: int64(len(replacePayload)),
		})
		if err != nil {
			b.Fatal(err)
		}

		if _, err := editor.Commit(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEditDelete measures deleting entries from an existing archive.
func BenchmarkEditDelete(b *testing.B) {
	template := createBenchPBO(b, 128)
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("edit-delete-%d.pbo", i))
		if err := copyBenchFile(template, out); err != nil {
			b.Fatal(err)
		}

		editor, err := OpenEditor(out, EditOptions{BackupKeep: 0})
		if err != nil {
			b.Fatal(err)
		}

		if err := editor.Delete("e/f0.txt", "e/f1.txt", "e/f2.txt"); err != nil {
			b.Fatal(err)
		}

		if _, err := editor.Commit(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkEditorDeleteDirLargeIndexMultiplePrefixes measures directory deletion over a large index.
func BenchmarkEditorDeleteDirLargeIndexMultiplePrefixes(b *testing.B) {
	state := makeBenchDeleteDirState(benchLargeIndexEntries)
	prefixes := []string{"grp_010", "grp_050", "grp_100", "grp_150"}
	prefixKeys := editorDirPrefixKeys(prefixes)
	removed := make([]int, 0)

	for i := range state {
		if hasAnyEditorDirPrefixKey(state[i].key, prefixKeys) {
			removed = append(removed, i)
		}
	}

	if len(removed) == 0 {
		b.Fatal("empty delete fixture")
	}

	b.ReportAllocs()

	for b.Loop() {
		applyEditDeleteDir(state, prefixes)

		for _, index := range removed {
			state[index].alive = true
		}
	}

	b.ReportMetric(float64(len(state)), "entries")
	b.ReportMetric(float64(len(prefixes)), "prefixes")
}

// BenchmarkReadEntryRawMemory measures a full-memory read of an uncompressed entry.
func BenchmarkReadEntryRawMemory(b *testing.B) {
	benchmarkReadEntryMemory(b, false)
}

// BenchmarkReadEntryCompressedMemory measures a full-memory read of a compressed entry.
func BenchmarkReadEntryCompressedMemory(b *testing.B) {
	benchmarkReadEntryMemory(b, true)
}

// BenchmarkSealedTransform64MiBCountingIO reports exact I/O calls for a 64 MiB transform.
func BenchmarkSealedTransform64MiBCountingIO(b *testing.B) {
	data := createBenchSealedPayload(b, 64<<20)
	key := sealedTestKey()

	var readCalls, writeCalls int64

	b.ReportAllocs()

	for b.Loop() {
		ra := &countingReaderAt{ReaderAt: bytes.NewReader(data)}
		wa := &countingWriterAt{data: data}

		if err := applySealedTransformToReadWriteAt(ra, wa, int64(len(data)), &key); err != nil {
			b.Fatal(err)
		}

		readCalls = ra.calls
		writeCalls = wa.calls
	}

	b.ReportMetric(float64(readCalls), "readat/op")
	b.ReportMetric(float64(writeCalls), "writeat/op")
}

// ReadAt delegates the read and increments the call counter.
func (r *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	r.calls++
	n, err := r.ReaderAt.ReadAt(p, off)
	r.bytesRead += int64(n)

	return n, err
}

// WriteAt copies bytes into the buffer and increments the call counter.
func (w *countingWriterAt) WriteAt(p []byte, off int64) (int, error) {
	w.calls++
	if off < 0 || off+int64(len(p)) > int64(len(w.data)) {
		return 0, io.ErrShortWrite
	}

	copy(w.data[int(off):], p)

	return len(p), nil
}

// Write appends bytes at the current position and extends the buffer as needed.
func (s *seekBuffer) Write(p []byte) (int, error) {
	needed := s.pos + len(p)
	if needed > len(s.buf) {
		s.buf = append(s.buf, make([]byte, needed-len(s.buf))...)
	}

	copy(s.buf[s.pos:], p)

	s.pos += len(p)

	return len(p), nil
}

// Seek moves the current position within the in-memory benchmark buffer.
func (s *seekBuffer) Seek(offset int64, whence int) (int64, error) {
	var abs int64

	switch whence {
	case io.SeekStart:
		abs = offset

	case io.SeekCurrent:
		abs = int64(s.pos) + offset

	case io.SeekEnd:
		abs = int64(len(s.buf)) + offset

	default:
		return 0, fmt.Errorf("seekBuffer: invalid whence %d", whence)
	}

	if abs < 0 {
		return 0, errors.New("seekBuffer: negative position")
	}

	s.pos = int(abs)

	return abs, nil
}

// BenchmarkPackLargeIndexMemory packs 52,536 entries into an in-memory seekable buffer.
// Isolates index-build and patch-loop CPU cost from disk I/O.
// Uses the Seek+Write fallback path (seekBuffer does not implement WriteAt).
func BenchmarkPackLargeIndexMemory(b *testing.B) {
	inputs := makeLargeIndexInputs(b)
	opts := PackOptions{}

	b.ReportAllocs()

	for b.Loop() {
		var sb seekBuffer

		if _, err := Pack(context.Background(), &sb, inputs, opts); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPackLargeIndexFile packs 52,536 entries into a real *os.File.
// Exercises the WriteAt fast path (once the patch-loop fix lands) and includes actual disk I/O cost.
func BenchmarkPackLargeIndexFile(b *testing.B) {
	inputs := makeLargeIndexInputs(b)
	opts := PackOptions{}
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("large%d.pbo", i))

		f, err := os.Create(out)
		if err != nil {
			b.Fatal(err)
		}

		_, packErr := Pack(context.Background(), f, inputs, opts)
		closeErr := f.Close()

		if packErr != nil {
			b.Fatal(packErr)
		}

		if closeErr != nil {
			b.Fatal(closeErr)
		}
	}
}

// BenchmarkPackAndHashFileLargeIndex measures PackAndHashFile end-to-end with 52,536 entries.
// It includes hash1 computation (only payload region re-read) and inline trailer write.
func BenchmarkPackAndHashFileLargeIndex(b *testing.B) {
	inputs := makeLargeIndexInputs(b)
	opts := PackOptions{}
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("large%d.pbo", i))

		_, _, err := PackAndHashFile(context.Background(), out, inputs, opts, SignVersionV3, GameTypeDayZ)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// makeLargeIndexInputs builds the 52,536-entry input slice used by large-index pack benchmarks.
func makeLargeIndexInputs(b *testing.B) []Input {
	b.Helper()

	inputs := make([]Input, benchLargeIndexEntries)
	open := benchOpenBytes(bytes.Repeat([]byte("x"), 96))

	for i := range inputs {
		inputs[i] = Input{
			Path:     benchmarkLargePath(i),
			Open:     open,
			SizeHint: 96,
		}
	}

	return inputs
}

// benchmarkExtractWithSanitize benchmarks full extract flow with optional path sanitization.
func benchmarkExtractWithSanitize(b *testing.B, sanitizeNames bool) {
	path := createBenchPBO(b, benchDefaultEntries)
	dir := b.TempDir()
	opts := ExtractOptions{
		MaxWorkers: 4,
		RawNames:   !sanitizeNames,
	}

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		r, err := Open(path)
		if err != nil {
			b.Fatal(err)
		}

		out := filepath.Join(dir, "ext", fmt.Sprintf("run%d", i))
		if err := os.MkdirAll(out, 0o750); err != nil {
			_ = r.Close()

			b.Fatal(err)
		}

		err = r.Extract(context.Background(), out, opts)
		if closeErr := r.Close(); closeErr != nil {
			b.Fatal(closeErr)
		}

		if err != nil {
			b.Fatal(err)
		}
	}
}

// benchmarkLookupNames returns deterministic lookup sample for index benchmarks.
func benchmarkLookupNames(entries []EntryInfo) []string {
	if len(entries) == 0 {
		return nil
	}

	const sampleSize = 2048

	names := make([]string, 0, sampleSize)
	step := max(len(entries)/sampleSize, 1)

	for i := 0; i < len(entries); i += step {
		names = append(names, entries[i].Path)
		if len(names) >= sampleSize {
			break
		}
	}

	return names
}

// linearFindEntryByName is a benchmark-only baseline for O(n) path lookup.
func linearFindEntryByName(entries []EntryInfo, name string) *EntryInfo {
	lookupName := NormalizePath(name)
	for i := range entries {
		if NormalizePath(entries[i].Path) == lookupName {
			return &entries[i]
		}
	}

	return nil
}

// benchmarkPackWithCompressionRule measures packing with one compression selection rule.
func benchmarkPackWithCompressionRule(b *testing.B, rule string) {
	data := bytes.Repeat([]byte("x"), 2000)
	inputs := make([]Input, 10)

	for i := range inputs {
		inputs[i] = Input{
			Path: filepath.Join("data", fmt.Sprintf("f%d.dat", i)),
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(data)), nil
			},
			SizeHint: int64(len(data)),
		}
	}

	opts := PackOptions{Compress: true, CompressRules: includeRules(rule)}
	dir := b.TempDir()

	b.ReportAllocs()

	for i := 0; b.Loop(); i++ {
		out := filepath.Join(dir, fmt.Sprintf("out%d.pbo", i))

		f, err := os.Create(out)
		if err != nil {
			b.Fatal(err)
		}

		_, packErr := Pack(context.Background(), f, inputs, opts)
		closeErr := f.Close()

		if packErr != nil {
			b.Fatal(packErr)
		}

		if closeErr != nil {
			b.Fatal(closeErr)
		}
	}
}

// benchmarkReadEntryMemory measures full-memory reads after fixture setup.
func benchmarkReadEntryMemory(b *testing.B, compressed bool) {
	const entryPath = "bench/read-entry.txt"

	payload := bytes.Repeat([]byte("read-entry-benchmark-data-"), 4096)
	path := createBenchReadEntryPBO(b, entryPath, payload, compressed)

	r, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}

	defer func() { _ = r.Close() }()

	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))

	for b.Loop() {
		data, err := r.ReadEntry(entryPath)
		if err != nil {
			b.Fatal(err)
		}

		if len(data) != len(payload) {
			b.Fatalf("ReadEntry returned %d bytes, want %d", len(data), len(payload))
		}
	}
}

// makeBenchDeleteDirState builds editor state for directory-deletion benchmarks outside the timed loop.
func makeBenchDeleteDirState(numEntries int) []plannedEditEntry {
	state := make([]plannedEditEntry, numEntries)
	for i := range numEntries {
		path := benchmarkLargePath(i)
		state[i] = plannedEditEntry{
			item:  rewriteEntry{path: path},
			key:   editorPathKey(path),
			alive: true,
		}
	}

	return state
}

// createBenchLargePayloadPBO creates a sparse large archive with one indexed entry.
func createBenchLargePayloadPBO(b *testing.B, size int64) string {
	b.Helper()

	path := createBenchPBO(b, 1)

	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		b.Fatal(err)
	}

	if err := file.Truncate(size); err != nil {
		_ = file.Close()

		b.Fatal(err)
	}

	if err := file.Close(); err != nil {
		b.Fatal(err)
	}

	return path
}

// createBenchReadEntryPBO creates one raw or compressed entry outside timing.
func createBenchReadEntryPBO(b *testing.B, entryPath string, payload []byte, compressed bool) string {
	b.Helper()

	out := filepath.Join(b.TempDir(), "read-entry.pbo")
	input := Input{
		Path:     entryPath,
		Open:     benchOpenBytes(payload),
		SizeHint: int64(len(payload)),
	}
	opts := PackOptions{}

	if compressed {
		opts.Compress = true
		opts.CompressRules = includeRules("*.txt")
	}

	if _, err := PackFile(context.Background(), out, []Input{input}, opts); err != nil {
		b.Fatal(err)
	}

	return out
}

// createBenchSealedPayload creates a valid archive padded to the requested transform size.
func createBenchSealedPayload(b *testing.B, size int) []byte {
	b.Helper()

	path := createBenchLargePayloadPBO(b, int64(size))

	data, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}

	return data
}

// createBenchPBO builds a deterministic benchmark archive with fixed-size text entries.
func createBenchPBO(b *testing.B, numEntries int) string {
	b.Helper()

	dir := b.TempDir()
	out := filepath.Join(dir, "bench.pbo")
	inputs := make([]Input, numEntries)
	open := benchOpenBytes([]byte("content"))

	for i := range inputs {
		inputs[i] = Input{
			Path: filepath.Join("e", fmt.Sprintf("f%d.txt", i)),
			Open: open,
		}
	}

	if _, err := PackFile(context.Background(), out, inputs, PackOptions{}); err != nil {
		b.Fatal(err)
	}

	return out
}

// createBenchLargeIndexPBO builds a large index fixture with mixed extensions.
func createBenchLargeIndexPBO(b *testing.B) string {
	dir := b.TempDir()
	out := filepath.Join(dir, "bench-large.pbo")
	inputs := make([]Input, benchLargeIndexEntries)
	open := benchOpenBytes(bytes.Repeat([]byte("x"), 96))

	for i := range inputs {
		inputs[i] = Input{
			Path:     benchmarkLargePath(i),
			Open:     open,
			SizeHint: 96,
		}
	}

	if _, err := PackFile(context.Background(), out, inputs, PackOptions{}); err != nil {
		b.Fatal(err)
	}

	return out
}

// benchmarkLargePath returns deterministic long-ish paths for index-heavy benchmarks.
func benchmarkLargePath(i int) string {
	exts := [...]string{"c", "cfg", "hpp", "h", "bikb", "ext", "inc", "paa", "p3d", "rtm", "txt"}
	ext := exts[i%len(exts)]

	return filepath.Join(
		fmt.Sprintf("grp_%03d", i%173),
		fmt.Sprintf("pack_%03d", (i/173)%211),
		fmt.Sprintf("layer_%03d", (i/370)%257),
		fmt.Sprintf("entry_%05d_%08x.%s", i, int64(i)*2654435761, ext),
	)
}

// benchOpenBytes returns a reusable opener that creates a fresh reader for each call.
func benchOpenBytes(data []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

// copyBenchFile copies fixture file to destination path.
func copyBenchFile(src string, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return err
	}

	defer func() { _ = root.Close() }()

	return root.WriteFile(filepath.Base(dst), data, 0o600)
}
