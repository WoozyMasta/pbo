// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
	"sync/atomic"
)

const (
	// readerScanChunkSize is a chunk size used by null-terminated string scanner.
	readerScanChunkSize = 256
	// readerEntryBufferSize is a sequential read buffer for entry table parsing.
	readerEntryBufferSize = 64 * 1024
	// readerInitialEntryCapacity avoids payload-sized metadata preallocation.
	readerInitialEntryCapacity = 128
	// defaultMaxHeaderFieldBytes bounds one property key or value.
	defaultMaxHeaderFieldBytes = 1 << 20
	// defaultMaxHeaderProperties bounds named property count.
	defaultMaxHeaderProperties = 1 << 16
	// defaultMaxEntries bounds parsed index metadata growth.
	defaultMaxEntries = 1 << 20
)

// defaultMaxHeaderSectionBytes bounds header and entry-name data read from an archive.
const defaultMaxHeaderSectionBytes int64 = 16 << 20

var (
	// entryTableReaderPool reuses buffered readers for sequential table parsing.
	entryTableReaderPool = sync.Pool{
		New: func() any {
			return bufio.NewReaderSize(bytes.NewReader(nil), readerEntryBufferSize)
		},
	}
)

// Reader provides read-only access to a parsed PBO file.
type Reader struct {
	// ra is the underlying random-access reader used for payload reads.
	ra io.ReaderAt
	// file is set when Reader owns an *os.File opened via Open.
	file *os.File
	// entryIndex maps ASCII-folded archive lookup keys to first matching view index.
	entryIndex map[string]int
	// header stores the fixed 21-byte PBO header block.
	header []byte
	// headers are kept in parse order for deterministic behavior.
	headers []headerPair
	// entries stores parsed immutable entry metadata.
	entries []EntryInfo
	// size is total source size in bytes.
	size int64
	// dataStart is absolute offset of first payload byte.
	dataStart int64
	// entryIndexOnce initializes entryIndex lazily on first path lookup.
	entryIndexOnce sync.Once
	// trailerVerifyOnce caches lazy public trailer verification.
	trailerVerifyOnce sync.Once
	// mu guards closed state and close operation.
	mu sync.Mutex
	// sha1Trailer stores optional trailer hash when present.
	sha1Trailer [shaSize]byte
	// trailerCandidate reports a structurally plausible optional trailer.
	trailerCandidate bool
	// trailerVerified reports whether the candidate digest matches archive content.
	trailerVerified bool
	// trailerStatus stores the non-blocking verification state for plain archives.
	trailerStatus atomic.Uint32
	// closed reports whether Close was already called.
	closed bool
}

// headerPair is internal parsed representation of header key-value pair.
type headerPair struct {
	// Key is a header key string.
	Key string
	// Value is header value paired with Key.
	Value string
}

// ReadTrailerDigest reads the digest stored in the final SHA-1 trailer, when present.
//
// It reads only the final 21 bytes and does not verify the digest or establish
// that the trailer is structurally valid for the archive's payload layout.
// Sealed PBO trailers are outside the transformed payload region
// and are read directly, like plain PBO trailers.
func ReadTrailerDigest(ra io.ReaderAt, size int64) ([shaSize]byte, bool, error) {
	if ra == nil {
		return [shaSize]byte{}, false, ErrNilReader
	}

	if size < shaSize+1 {
		return [shaSize]byte{}, false, nil
	}

	var tail [shaSize + 1]byte

	n, err := ra.ReadAt(tail[:], size-int64(len(tail)))

	if err != nil && (err != io.EOF || n != len(tail)) {
		return [shaSize]byte{}, false, fmt.Errorf("read trailer digest: %w", err)
	}

	if n != len(tail) {
		return [shaSize]byte{}, false, fmt.Errorf("read trailer digest: %w", io.ErrUnexpectedEOF)
	}

	if tail[0] != 0 {
		return [shaSize]byte{}, false, nil
	}

	var digest [shaSize]byte

	copy(digest[:], tail[1:])

	return digest, true, nil
}

// Open opens PBO file by path and parses index/header structures.
func Open(path string) (*Reader, error) {
	return OpenWithOptions(path, ReaderOptions{})
}

// OpenWithOptions opens PBO file by path and parses index/header structures using explicit reader options.
func OpenWithOptions(path string, opts ReaderOptions) (*Reader, error) {
	opts.applyDefaults()

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open PBO: %w", err)
	}

	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()

		return nil, fmt.Errorf("stat: %w", err)
	}

	r, err := NewReaderFromReaderAtWithOptions(f, fi.Size(), opts)
	if err != nil {
		_ = f.Close()

		return nil, err
	}

	r.file = f

	return r, nil
}

// NewReaderFromReaderAt parses PBO from existing ReaderAt and known size.
func NewReaderFromReaderAt(ra io.ReaderAt, size int64) (*Reader, error) {
	return NewReaderFromReaderAtWithOptions(ra, size, ReaderOptions{})
}

// NewReaderFromReaderAtWithOptions parses PBO from existing ReaderAt and known size using explicit reader options.
func NewReaderFromReaderAtWithOptions(ra io.ReaderAt, size int64, opts ReaderOptions) (*Reader, error) {
	opts.applyDefaults()

	readerAt, err := prepareReaderAtWithSealedOptions(ra, size, opts.SealedKey, opts.TrailerMode, opts.Limits)
	if err != nil {
		return nil, err
	}

	r := &Reader{ra: readerAt, size: size}
	if err := r.parse(readerAt, size, opts); err != nil {
		return nil, err
	}

	return r, nil
}

// Entries returns a copy of the raw parsed entry list.
func (r *Reader) Entries() []EntryInfo {
	if r == nil {
		return nil
	}

	entries := make([]EntryInfo, len(r.entries))
	copy(entries, r.entries)

	return entries
}

// EntriesView returns the raw internal entry slice without copying.
// Callers must not modify the returned slice or its elements.
// Suitable for read-only listing and UI polling where avoiding the copy matters.
func (r *Reader) EntriesView() []EntryInfo {
	if r == nil {
		return nil
	}

	return r.entries
}

// RangeEntries calls fn for each entry in index order.
// Iteration stops early when fn returns false.
func (r *Reader) RangeEntries(fn func(EntryInfo) bool) {
	if r == nil {
		return
	}

	for _, e := range r.entries {
		if !fn(e) {
			return
		}
	}
}

// Headers returns parsed headers in original order.
func (r *Reader) Headers() []HeaderPair {
	if r == nil {
		return nil
	}

	out := make([]HeaderPair, len(r.headers))
	for i := range r.headers {
		out[i].Key = r.headers[i].Key
		out[i].Value = r.headers[i].Value
	}

	return out
}

// Close closes the underlying file if reader owns one.
func (r *Reader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return nil
	}

	r.closed = true
	if r.file != nil {
		return r.file.Close()
	}

	return nil
}

// SHA1Trailer returns the optional trailer digest only when its content hash verifies.
// Verification reads the archive contents; call it from a worker when needed.
func (r *Reader) SHA1Trailer() ([20]byte, bool) {
	if r == nil || !r.trailerCandidate {
		var z [20]byte

		return z, false
	}

	r.trailerVerifyOnce.Do(func() {
		plainArchive := true
		if _, sealed := r.ra.(*sealedReaderAt); sealed {
			plainArchive = false
		}

		if plainArchive {
			r.trailerStatus.Store(uint32(TrailerStatusVerifying))
		}

		r.mu.Lock()
		defer r.mu.Unlock()

		if r.closed {
			if plainArchive {
				r.trailerStatus.Store(uint32(TrailerStatusFailed))
			}

			return
		}

		got, ok, err := verifySHA1Trailer(r.ra, r.size)
		r.trailerVerified = err == nil && ok && got == r.sha1Trailer

		if plainArchive {
			switch {
			case err != nil:
				r.trailerStatus.Store(uint32(TrailerStatusFailed))

			case r.trailerVerified:
				r.trailerStatus.Store(uint32(TrailerStatusVerified))

			default:
				r.trailerStatus.Store(uint32(TrailerStatusInvalid))
			}
		}
	})

	if !r.trailerVerified {
		var z [20]byte

		return z, false
	}

	return r.sha1Trailer, true
}

// SHA1TrailerCandidate returns the structurally detected trailer digest without verifying it.
// The returned value is a revision hint, not proof that the archive payload matches the digest.
func (r *Reader) SHA1TrailerCandidate() ([20]byte, bool) {
	if r == nil || !r.trailerCandidate {
		return [shaSize]byte{}, false
	}

	return r.sha1Trailer, true
}

// TrailerStatus returns the known plain-archive trailer state without reading payload data.
// Sealed archives and nil readers return TrailerStatusUnknown.
// Call SHA1Trailer from a worker to verify a candidate without blocking the caller.
func (r *Reader) TrailerStatus() TrailerStatus {
	if r == nil || r.ra == nil {
		return TrailerStatusUnknown
	}

	if _, sealed := r.ra.(*sealedReaderAt); sealed {
		return TrailerStatusUnknown
	}

	if status := TrailerStatus(r.trailerStatus.Load()); status != TrailerStatusUnknown {
		return status
	}

	if r.trailerCandidate {
		return TrailerStatusCandidate
	}

	return TrailerStatusAbsent
}

// parse reads and validates PBO structure from ReaderAt.
func (r *Reader) parse(ra io.ReaderAt, size int64, opts ReaderOptions) error {
	parsed, err := parseRawMetadata(ra, size, opts.Limits)
	if err != nil {
		return err
	}

	r.header = parsed.header
	r.headers = parsed.headers
	r.entries = parsed.entries
	r.dataStart = parsed.dataStart

	// OffsetMode defines how payload offsets are resolved:
	// sequential from payload start, stored offsets, or strict stored validation.
	if err := resolveEntryOffsets(r.entries, r.dataStart, size, opts.OffsetMode); err != nil {
		return err
	}

	payloadEnd := expectedPayloadEnd(r.entries, r.dataStart)

	trailerCandidate, digest, err := detectPlainTrailer(ra, size, payloadEnd, opts.TrailerMode)
	if err != nil {
		return err
	}

	r.trailerCandidate = trailerCandidate
	r.sha1Trailer = digest

	if _, sealed := ra.(*sealedReaderAt); !sealed {
		status := TrailerStatusAbsent
		if trailerCandidate {
			status = TrailerStatusCandidate
		}

		r.trailerStatus.Store(uint32(status))
	}

	return nil
}

// detectPlainTrailer applies structural checks without hashing the archive during Open.
func detectPlainTrailer(ra io.ReaderAt, size, payloadEnd int64, mode TrailerMode) (bool, [20]byte, error) {
	var digest [20]byte

	if mode == TrailerModeAbsent {
		return false, digest, nil
	}

	if size < shaSize+1 {
		if mode == TrailerModePresent {
			return false, digest, ErrTrailerTooShort
		}

		return false, digest, nil
	}

	var tail [shaSize + 1]byte

	if _, err := ra.ReadAt(tail[:], size-int64(len(tail))); err != nil {
		return false, digest, fmt.Errorf("read trailer candidate: %w", err)
	}

	if tail[0] != 0 {
		if mode == TrailerModePresent {
			return false, digest, ErrInvalidTrailerPrefix
		}

		return false, digest, nil
	}

	if mode == TrailerModeAuto && payloadEnd != size-int64(len(tail)) {
		return false, digest, nil
	}

	copy(digest[:], tail[1:])

	return true, digest, nil
}

// expectedPayloadEnd returns the greatest end offset among resolved entries.
func expectedPayloadEnd(entries []EntryInfo, emptyEnd int64) int64 {
	end := emptyEnd

	for _, entry := range entries {
		entryEnd := int64(entry.Offset) + int64(entry.DataSize)
		if entryEnd > end {
			end = entryEnd
		}
	}

	return end
}

// parseRawMetadata reads lossless header and index data shared by Reader and list APIs.
func parseRawMetadata(ra io.ReaderAt, size int64, limits ReaderLimits) (*Reader, error) {
	limits.applyDefaults()

	if ra == nil {
		return nil, ErrNilReader
	}

	br := entryTableReaderPool.Get().(*bufio.Reader) //nolint:forcetypeassert // pool contains only *bufio.Reader
	br.Reset(io.NewSectionReader(ra, 0, size))

	defer entryTableReaderPool.Put(br)

	headers := make([]headerPair, 0, 4)

	header, tableOffset, err := scanHeaderSectionBuffered(
		ra, br, size, limits, func(key, value string) {
			headers = append(headers, headerPair{Key: key, Value: value})
		},
	)
	if err != nil {
		return nil, err
	}

	entryCapacity := min(readerInitialEntryCapacity, limits.MaxEntries)
	parsed := &Reader{
		ra:      ra,
		size:    size,
		header:  header,
		headers: headers,
		entries: make([]EntryInfo, 0, entryCapacity),
	}

	dataStart, err := parsed.parseEntriesBuffered(br, tableOffset, size, limits)
	if err != nil {
		return nil, err
	}

	parsed.dataStart = dataStart

	return parsed, nil
}

// parseHeaderSection parses bounded fixed header and key-value pairs.
func parseHeaderSection(ra io.ReaderAt, size int64, limits ReaderLimits) ([]headerPair, int64, error) {
	headers := make([]headerPair, 0, 4)

	offset, err := scanHeaderSection(ra, size, limits, func(key, value string) {
		headers = append(headers, headerPair{Key: key, Value: value})
	})
	if err != nil {
		return nil, 0, err
	}

	return headers, offset, nil
}

// scanHeaderSection validates each property and visits it in wire order.
func scanHeaderSection(
	ra io.ReaderAt,
	size int64,
	limits ReaderLimits,
	visit func(key, value string),
) (int64, error) {
	if ra == nil {
		return 0, ErrNilReader
	}

	if size < headerSize {
		return 0, fmt.Errorf("%w: short header", ErrInvalidHeader)
	}

	br := entryTableReaderPool.Get().(*bufio.Reader) //nolint:forcetypeassert // pool contains only *bufio.Reader
	br.Reset(io.NewSectionReader(ra, 0, size))

	defer entryTableReaderPool.Put(br)

	_, offset, err := scanHeaderSectionBuffered(ra, br, size, limits, visit)

	return offset, err
}

// scanHeaderSectionBuffered parses bounded properties from a stream positioned at the PBO start.
func scanHeaderSectionBuffered(
	ra io.ReaderAt,
	br *bufio.Reader,
	size int64,
	limits ReaderLimits,
	visit func(key, value string),
) ([]byte, int64, error) {
	if ra == nil {
		return nil, 0, ErrNilReader
	}

	if size < headerSize {
		return nil, 0, fmt.Errorf("%w: short header", ErrInvalidHeader)
	}

	limits.applyDefaults()

	header := make([]byte, headerSize)
	if _, err := io.ReadFull(br, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, 0, fmt.Errorf("%w: short header", ErrInvalidHeader)
		}

		return nil, 0, fmt.Errorf("read header: %w", err)
	}

	// The first directory entry must be "Vers".
	if MimeType(binary.LittleEndian.Uint32(header[1:5])) != MimeHeader {
		return nil, 0, ErrInvalidHeader
	}

	off := int64(headerSize)
	headerEnd := size

	if remaining := size - off; remaining > limits.MaxHeaderSectionBytes {
		headerEnd = off + limits.MaxHeaderSectionBytes
	}

	var spill []byte

	for count := 0; ; count++ {
		key, n, err := readHeaderFieldBuffered(br, size, headerEnd, off, limits.MaxHeaderFieldBytes, &spill)
		if err != nil {
			return nil, 0, fmt.Errorf("read header key: %w", err)
		}

		off += int64(n)

		if key == "" {
			break
		}

		if count >= limits.MaxHeaderProperties {
			return nil, 0, fmt.Errorf(
				"%w: more than %d header properties",
				ErrReaderLimitExceeded, limits.MaxHeaderProperties,
			)
		}

		value, n, err := readHeaderFieldBuffered(br, size, headerEnd, off, limits.MaxHeaderFieldBytes, &spill)
		if err != nil {
			return nil, 0, fmt.Errorf("read header value: %w", err)
		}

		off += int64(n)

		visit(key, value)
	}

	return header, off, nil
}

// readHeaderFieldBuffered reads one bounded NUL-terminated property from the shared stream.
func readHeaderFieldBuffered(
	br *bufio.Reader,
	sourceSize, headerEnd, offset int64,
	maxFieldBytes int,
	spill *[]byte,
) (string, int, error) {
	if offset >= headerEnd {
		if headerEnd < sourceSize {
			return "", 0, fmt.Errorf(
				"%w: header section exceeds %d bytes",
				ErrReaderLimitExceeded,
				headerEnd-int64(headerSize),
			)
		}

		return "", 0, io.EOF
	}

	remaining := max(headerEnd-offset-1, 0)
	fieldLimit := min(maxFieldBytes, int(min(remaining, int64(maxFieldBytes))))
	value, n, err := readNullTerminatedBuffered(br, spill, fieldLimit)

	if err != nil && errors.Is(err, io.EOF) && headerEnd < sourceSize {
		return "", 0, fmt.Errorf(
			"%w: header section exceeds %d bytes",
			ErrReaderLimitExceeded,
			headerEnd-int64(headerSize),
		)
	}

	if errors.Is(err, ErrFileNameTooLong) {
		if fieldLimit == maxFieldBytes {
			return "", 0, fmt.Errorf("%w: header field exceeds %d bytes", ErrReaderLimitExceeded, maxFieldBytes)
		}

		return "", 0, ErrReaderLimitExceeded
	}

	return value, n, err
}

// parseEntriesBuffered parses entry records from index table and returns payload start offset.
func (r *Reader) parseEntriesBuffered(br *bufio.Reader, tableOffset, size int64, limits ReaderLimits) (int64, error) {
	if tableOffset >= size {
		return 0, fmt.Errorf("read entry filename: %w", io.EOF)
	}

	off := tableOffset

	var spill []byte

	if r.entries == nil {
		entryCapacity := min(readerInitialEntryCapacity, limits.MaxEntries)
		r.entries = make([]EntryInfo, 0, entryCapacity)
	}

	for {
		filename, nameBytes, err := readNullTerminatedBuffered(br, &spill, limits.MaxEntryNameBytes)
		if err != nil {
			return 0, fmt.Errorf("read entry filename: %w", err)
		}

		off += int64(nameBytes)

		var fields [20]byte

		if _, err := io.ReadFull(br, fields[:]); err != nil {
			return 0, fmt.Errorf("read entry fields: %w", err)
		}

		off += int64(len(fields))
		mimeType := MimeType(binary.LittleEndian.Uint32(fields[0:4]))
		originalSize := binary.LittleEndian.Uint32(fields[4:8])
		offset := binary.LittleEndian.Uint32(fields[8:12])
		timestamp := binary.LittleEndian.Uint32(fields[12:16])
		dataSize := binary.LittleEndian.Uint32(fields[16:20])

		if filename == "" && mimeType == 0 && originalSize == 0 && offset == 0 && timestamp == 0 && dataSize == 0 {
			return off, nil
		}

		if len(r.entries) >= limits.MaxEntries {
			return 0, fmt.Errorf("%w: more than %d entries", ErrReaderLimitExceeded, limits.MaxEntries)
		}

		r.entries = appendEntryInfo(r.entries, EntryInfo{
			Path:         filename,
			Offset:       offset,
			DataSize:     dataSize,
			OriginalSize: originalSize,
			TimeStamp:    timestamp,
			MimeType:     mimeType,
		}, limits.MaxEntries)
	}
}

// appendEntryInfo doubles metadata capacity explicitly to avoid runtime growth churn.
func appendEntryInfo(entries []EntryInfo, entry EntryInfo, maxEntries int) []EntryInfo {
	if len(entries) == cap(entries) {
		newCapacity := cap(entries) * 2
		if newCapacity == 0 {
			newCapacity = readerInitialEntryCapacity
		}

		if newCapacity > maxEntries || newCapacity < cap(entries) {
			newCapacity = maxEntries
		}

		grown := make([]EntryInfo, len(entries), newCapacity)
		copy(grown, entries)

		entries = grown
	}

	return append(entries, entry)
}

// resolveEntryOffsets applies selected offset policy and validates payload bounds.
func resolveEntryOffsets(entries []EntryInfo, dataStart int64, totalSize int64, mode OffsetMode) error {
	switch mode {
	case OffsetModeSequential:
		if err := assignSequentialOffsets(entries, dataStart); err != nil {
			return err
		}

	case OffsetModeStoredCompat:
		usedStored, err := tryAssignStoredOffsets(entries, dataStart, totalSize)
		if err != nil {
			if err := assignSequentialOffsets(entries, dataStart); err != nil {
				return err
			}
		}

		if !usedStored {
			if err := assignSequentialOffsets(entries, dataStart); err != nil {
				return err
			}
		}

	case OffsetModeStoredStrict:
		usedStored, err := tryAssignStoredOffsets(entries, dataStart, totalSize)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidEntryOffset, err)
		}

		if !usedStored {
			if err := assignSequentialOffsets(entries, dataStart); err != nil {
				return err
			}
		}

	default:
		return fmt.Errorf("%w: unknown offset mode %q", ErrInvalidEntryOffset, mode)
	}

	if err := validateResolvedOffsets(entries, dataStart, totalSize); err != nil {
		return err
	}

	return nil
}

// assignSequentialOffsets derives payload offsets from dataStart and previous entry sizes.
func assignSequentialOffsets(entries []EntryInfo, dataStart int64) error {
	if dataStart < 0 || uint64(dataStart) > uint64(math.MaxUint32) {
		return fmt.Errorf("%w: data start offset %d", ErrSizeOverflow, dataStart)
	}

	current := uint32(dataStart)
	for i := range entries {
		entries[i].Offset = current

		if uint64(entries[i].DataSize) > uint64(math.MaxUint32-current) {
			return fmt.Errorf("%w: entry %s size would exceed 4 GiB", ErrSizeOverflow, entries[i].Path)
		}

		current += entries[i].DataSize
	}

	return nil
}

// tryAssignStoredOffsets tries to apply stored non-zero index offsets in relative or absolute form.
func tryAssignStoredOffsets(entries []EntryInfo, dataStart int64, totalSize int64) (bool, error) {
	if len(entries) == 0 {
		return false, nil
	}

	hasMeaningful := false

	for i := range entries {
		if entries[i].Offset != 0 {
			hasMeaningful = true

			break
		}
	}

	if !hasMeaningful {
		return false, nil
	}

	storedOffsets := make([]uint32, len(entries))
	for i := range entries {
		storedOffsets[i] = entries[i].Offset
	}

	first := entries[0].Offset
	tryOffsets := func(absolute bool) bool {
		// Each interpretation must start from the offsets read from the index.
		for i := range entries {
			entries[i].Offset = storedOffsets[i]
		}

		return assignStoredOffsets(entries, dataStart, totalSize, absolute) == nil
	}

	// Heuristic: first offset zero usually means relative, first >= dataStart usually absolute.
	tryRelativeFirst := first == 0 || int64(first) < dataStart
	if tryRelativeFirst {
		if tryOffsets(false) {
			return true, nil
		}

		if tryOffsets(true) {
			return true, nil
		}
	} else {
		if tryOffsets(true) {
			return true, nil
		}

		if tryOffsets(false) {
			return true, nil
		}
	}

	for i := range entries {
		entries[i].Offset = storedOffsets[i]
	}

	return false, errors.New("stored offsets are malformed")
}

// assignStoredOffsets applies stored offsets as absolute or relative-to-dataStart values.
func assignStoredOffsets(entries []EntryInfo, dataStart int64, totalSize int64, absolute bool) error {
	prev := int64(-1)
	adjust := dataStart

	if absolute {
		adjust = 0
	}

	for i := range entries {
		raw := int64(entries[i].Offset)
		resolved := raw + adjust

		if resolved < dataStart {
			return fmt.Errorf("entry %s offset before data start", entries[i].Path)
		}

		if resolved < 0 || uint64(resolved) > uint64(math.MaxUint32) {
			return fmt.Errorf("entry %s offset out of range", entries[i].Path)
		}

		if resolved < prev {
			return fmt.Errorf("entry %s offset is not monotonic", entries[i].Path)
		}

		end := resolved + int64(entries[i].DataSize)
		if end < resolved || end > totalSize {
			return fmt.Errorf("entry %s payload out of file bounds", entries[i].Path)
		}

		entries[i].Offset = uint32(resolved)
		prev = resolved
	}

	return nil
}

// validateResolvedOffsets validates final offsets regardless of policy branch.
func validateResolvedOffsets(entries []EntryInfo, dataStart int64, totalSize int64) error {
	for i := range entries {
		offset := int64(entries[i].Offset)
		if offset < dataStart {
			return fmt.Errorf("%w: entry %s offset before data start", ErrInvalidEntryOffset, entries[i].Path)
		}

		end := offset + int64(entries[i].DataSize)
		if end < offset || end > totalSize {
			return fmt.Errorf("%w: entry %s payload out of file bounds", ErrInvalidEntryOffset, entries[i].Path)
		}
	}

	return nil
}

// readNullTerminatedBuffered reads a bounded NUL-terminated string from the index stream.
func readNullTerminatedBuffered(br *bufio.Reader, spill *[]byte, maxBytes int) (string, int, error) {
	consumed := 0
	*spill = (*spill)[:0]

	for {
		chunk, err := br.ReadSlice(0)
		consumed += len(chunk)

		if errors.Is(err, bufio.ErrBufferFull) {
			if !appendBytesLimited(spill, chunk, maxBytes) {
				return "", 0, ErrFileNameTooLong
			}

			continue
		}

		if err != nil {
			if len(*spill)+len(chunk) > maxBytes {
				return "", 0, ErrFileNameTooLong
			}

			return "", 0, err
		}

		segment := chunk[:len(chunk)-1]
		if len(*spill)+len(segment) > maxBytes {
			return "", 0, ErrFileNameTooLong
		}

		if len(*spill) == 0 {
			return string(segment), consumed, nil
		}

		if !appendBytesLimited(spill, segment, maxBytes) {
			return "", 0, ErrFileNameTooLong
		}

		return string(*spill), consumed, nil
	}
}

// readNullTerminated reads a bounded zero-terminated string from a declared source range.
func readNullTerminated(ra io.ReaderAt, sourceSize, offset int64, maxBytes int, limitErr error) (string, int, error) {
	if offset < 0 || offset >= sourceSize {
		return "", 0, io.EOF
	}

	if maxBytes < 0 {
		return "", 0, limitErr
	}

	if limitErr == nil {
		limitErr = ErrReaderLimitExceeded
	}

	maxWireBytes := maxBytes
	if maxWireBytes < int(^uint(0)>>1) {
		maxWireBytes++
	}

	if available := sourceSize - offset; int64(maxWireBytes) > available {
		maxWireBytes = int(available)
	}

	total := 0

	var out []byte

	// Scan larger chunks to avoid one-byte ReadAt calls on large indices.
	var chunk [readerScanChunkSize]byte

	for total < maxWireBytes {
		readSize := min(len(chunk), maxWireBytes-total)
		n, err := ra.ReadAt(chunk[:readSize], offset+int64(total))

		if n > 0 {
			part := chunk[:n]
			if idx := bytes.IndexByte(part, 0); idx >= 0 {
				if total+idx > maxBytes {
					return "", 0, limitErr
				}

				consumed := total + idx + 1
				if len(out) == 0 {
					return string(part[:idx]), consumed, nil
				}

				if !appendBytesLimited(&out, part[:idx], maxBytes) {
					return "", 0, limitErr
				}

				return string(out), consumed, nil
			}

			if total+n > maxBytes {
				return "", 0, limitErr
			}

			if !appendBytesLimited(&out, part, maxBytes) {
				return "", 0, limitErr
			}

			total += n
		}

		if err != nil {
			return "", 0, err
		}

		if n == 0 {
			return "", 0, io.EOF
		}
	}

	return "", 0, limitErr
}

// appendBytesLimited grows a byte slice without exceeding its configured capacity bound.
func appendBytesLimited(dst *[]byte, data []byte, maxBytes int) bool {
	needed := len(*dst) + len(data)
	if needed > maxBytes {
		return false
	}

	if needed > cap(*dst) {
		newCapacity := min(max(readerScanChunkSize, cap(*dst)*2), maxBytes)
		newCapacity = max(newCapacity, needed)
		grown := make([]byte, len(*dst), newCapacity)
		copy(grown, *dst)

		*dst = grown
	}

	*dst = append(*dst, data...)

	return true
}
