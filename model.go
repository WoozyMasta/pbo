// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"io"
	"time"

	"github.com/woozymasta/pathrules"
)

// FileExtension is the PBO file extension.
const FileExtension = ".pbo"

// Internal binary layout and format limits.
const (
	headerSize = 21      // fixed PBO header size in bytes
	shaSize    = 20      // SHA1 digest size in trailer
	crcSize    = 4       // CRC size in bytes
	maxNameLen = 512     // max entry filename length
	maxPBOData = 1 << 32 // max addressable payload in classic PBO (4 GiB)
)

// Default packer tuning values.
const (
	DefaultWriteBuffer     = 4 * 1024 * 1024
	LargeWriteBuffer       = 16 * 1024 * 1024
	DefaultMinCompressSize = 512
	DefaultMaxCompressSize = 16 * 1024 * 1024
)

// MimeType is the 4-byte PBO entry type (stored little-endian).
type MimeType uint32

// PBO entry mime constants.
const (
	// MimeHeader marks the first header record ("Vers").
	MimeHeader MimeType = 0x56657273
	// MimeCompress marks LZSS-compressed data ("Cprs").
	MimeCompress MimeType = 0x43707273
	// MimeEncoded marks VBS-encrypted data ("Enco").
	MimeEncoded MimeType = 0x456e6372
	// MimeNil marks uncompressed or terminator entry.
	MimeNil MimeType = 0x00000000
)

// HashSet contains signature hashes for one PBO.
type HashSet struct {
	// Hash1 is SHA1 of the full PBO data (without trailer).
	Hash1 [20]byte `json:"hash1" yaml:"hash1"`
	// Hash2 is composed from hash1, name hash, and prefix rules.
	Hash2 [20]byte `json:"hash2" yaml:"hash2"`
	// Hash3 is composed from file hash, name hash, and prefix rules.
	Hash3 [20]byte `json:"hash3" yaml:"hash3"`
}

// EntryInfo describes a single parsed PBO entry.
type EntryInfo struct {
	// Path is the raw archive path, or its rewritten value in a derived entry view.
	Path string `json:"path" yaml:"path"`
	// Offset is byte offset of entry payload.
	Offset uint32 `json:"offset" yaml:"offset"`
	// DataSize is stored payload size in bytes.
	DataSize uint32 `json:"data_size" yaml:"data_size"`
	// OriginalSize is uncompressed size for compressed entries; zero otherwise.
	OriginalSize uint32 `json:"original_size,omitempty" yaml:"original_size,omitempty"`
	// TimeStamp is Unix timestamp from entry record.
	TimeStamp uint32 `json:"timestamp,omitempty" yaml:"timestamp,omitempty"`
	// MimeType stores entry mime marker.
	MimeType MimeType `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
}

// IsCompressed reports whether this entry is stored with LZSS compression.
func (e *EntryInfo) IsCompressed() bool {
	return e.MimeType == MimeCompress || (e.OriginalSize != 0 && e.DataSize < e.OriginalSize)
}

// Input describes one source stream to be packed into a PBO entry.
type Input struct {
	// ModTime is optional entry timestamp.
	ModTime time.Time `json:"mod_time" yaml:"mod_time"`
	// Open returns raw source stream for this entry.
	Open func() (io.ReadCloser, error) `json:"-" yaml:"-"`
	// Path is destination path inside PBO.
	Path string `json:"path" yaml:"path"`
	// SizeHint is expected size in bytes (zero when unknown).
	SizeHint int64 `json:"size_hint,omitempty" yaml:"size_hint,omitempty"`
}

// HeaderPair is a PBO header key-value pair written in provided order.
type HeaderPair struct {
	Key   string `json:"key" yaml:"key"`
	Value string `json:"value" yaml:"value"`
}

// SealedKey is a fixed 16-byte key used by the sealed transform.
type SealedKey [16]byte

// PackEntryProgress contains one completed entry write event from pack flow.
type PackEntryProgress struct {
	// Path is entry path written to archive.
	Path string `json:"path" yaml:"path"`
	// Offset is payload offset in resulting archive.
	Offset uint32 `json:"offset" yaml:"offset"`
	// DataSize is stored payload size in bytes.
	DataSize uint32 `json:"data_size" yaml:"data_size"`
	// OriginalSize is original size for compressed entries; zero for raw entries.
	OriginalSize uint32 `json:"original_size,omitempty" yaml:"original_size,omitempty"`
	// MimeType is stored entry mime marker.
	MimeType MimeType `json:"mime_type,omitempty" yaml:"mime_type,omitempty"`
	// CompressionCandidate reports whether compression path was selected for this input entry.
	CompressionCandidate bool `json:"compression_candidate,omitempty" yaml:"compression_candidate,omitempty"`
	// Compressed reports whether compressed payload was actually written.
	Compressed bool `json:"compressed,omitempty" yaml:"compressed,omitempty"`
}

// PackOptions configures pack behavior.
type PackOptions struct {
	// OnEntryDone is called after one entry is fully written to archive payload.
	OnEntryDone func(entry PackEntryProgress) `json:"-" yaml:"-"`
	// SealedKey enables the sealed transform when set.
	// Nil keeps standard plain PBO read/write behavior.
	SealedKey *SealedKey `json:"sealed_key,omitempty" yaml:"sealed_key,omitempty"`
	// signHashGameType is the game type used for inline file hash during pack; set by PackAndHash*.
	signHashGameType GameType
	// Headers are written in deterministic order.
	Headers []HeaderPair `json:"headers,omitempty" yaml:"headers,omitempty"`
	// CompressRules override the automatic profile with ordered path rules.
	CompressRules []pathrules.Rule `json:"compress_rules,omitempty" yaml:"compress_rules,omitempty"`
	// WriterBufferSize is buffered writer size in bytes.
	WriterBufferSize int `json:"writer_buffer_size,omitempty" yaml:"writer_buffer_size,omitempty"`
	// MinCompressSize is a caller-controlled global minimum compression size.
	// Zero uses automatic profile limits, or 512 bytes with explicit rules.
	MinCompressSize uint32 `json:"min_compress_size,omitempty" yaml:"min_compress_size,omitempty"`
	// MaxCompressSize bounds raw candidate buffering; one extra byte detects fallback.
	// Codec output may add temporary memory.
	// Default is 16 MiB. Larger inputs are streamed raw even when SizeHint is too small.
	MaxCompressSize uint32 `json:"max_compress_size,omitempty" yaml:"max_compress_size,omitempty"`
	// signHashVersion enables streaming fileHash computation during pack; set by PackAndHash*.
	// Zero disables inline hashing. Skipped for sealed PBOs (bytes change after sealing).
	signHashVersion SignVersion
	// CompressMatcherOptions control compression path rule matching.
	CompressMatcherOptions pathrules.MatcherOptions `json:"compress_matcher_options,omitzero" yaml:"compress_matcher_options,omitzero"`
	// Compress enables compression. Without rules, the automatic format profile is used.
	Compress bool `json:"compress,omitempty" yaml:"compress,omitempty"`
}

// PackResult contains pack output statistics.
type PackResult struct {
	// WrittenEntries is number of entries written to archive.
	WrittenEntries int `json:"written_entries" yaml:"written_entries"`
	// DataSize is total payload bytes written.
	DataSize int64 `json:"data_size" yaml:"data_size"`
	// IndexSize is total index bytes written.
	IndexSize int64 `json:"index_size" yaml:"index_size"`
	// RawBytes is total bytes written for uncompressed payload entries.
	RawBytes int64 `json:"raw_bytes,omitempty" yaml:"raw_bytes,omitempty"`
	// CompressedBytes is total bytes written for compressed payload entries.
	CompressedBytes int64 `json:"compressed_bytes,omitempty" yaml:"compressed_bytes,omitempty"`
	// CompressedEntries is number of entries written with compressed payload.
	CompressedEntries int `json:"compressed_entries,omitempty" yaml:"compressed_entries,omitempty"`
	// SkippedCompressionEntries is number of compression candidates stored as raw payload.
	SkippedCompressionEntries int `json:"skipped_compression_entries,omitempty" yaml:"skipped_compression_entries,omitempty"`
	// Duration is end-to-end pack core duration.
	Duration time.Duration `json:"duration,omitempty" yaml:"duration,omitempty"`
}

// EditOptions configures file-based archive edit flow.
type EditOptions struct {
	// PackOptions are applied for added/replaced entries during commit.
	PackOptions PackOptions `json:"pack_options,omitzero" yaml:"pack_options,omitzero"`
	// BackupKeep controls how many backup generations are kept after successful commit.
	// 0 means remove backup, 1 keeps only `<archive>.bak`, N keeps `.bak` + `.bak.1..N-1`.
	BackupKeep int `json:"backup_keep,omitempty" yaml:"backup_keep,omitempty"`
}

// OffsetMode controls how reader resolves payload offsets from index table.
type OffsetMode string

// Reader offset resolution modes.
const (
	// OffsetModeSequential ignores stored index offsets and derives payload offsets sequentially.
	OffsetModeSequential OffsetMode = "sequential"
	// OffsetModeStoredCompat tries to use non-zero stored offsets and falls back to sequential on malformed data.
	OffsetModeStoredCompat OffsetMode = "stored_compat"
	// OffsetModeStoredStrict requires stored non-zero offsets to be valid and fails otherwise.
	OffsetModeStoredStrict OffsetMode = "stored_strict"
)

// TrailerMode controls how the optional 21-byte SHA1 trailer is interpreted.
type TrailerMode string

const (
	// TrailerModeAuto detects a structurally plausible PBO trailer without hashing it.
	TrailerModeAuto TrailerMode = "auto"
	// TrailerModePresent forces the reader to treat the final 21 bytes as a trailer.
	TrailerModePresent TrailerMode = "present"
	// TrailerModeAbsent forces the reader to include all source bytes as archive content.
	TrailerModeAbsent TrailerMode = "absent"
)

// TrailerStatus reports the known state of a plain PBO's optional SHA1 trailer.
type TrailerStatus uint32

const (
	// TrailerStatusUnknown means the status is unavailable, including for sealed archives.
	TrailerStatusUnknown TrailerStatus = iota
	// TrailerStatusAbsent means no structurally plausible trailer was detected.
	TrailerStatusAbsent
	// TrailerStatusCandidate means a trailer candidate was detected but not verified.
	TrailerStatusCandidate
	// TrailerStatusVerifying means the candidate hash is being checked.
	TrailerStatusVerifying
	// TrailerStatusVerified means the candidate hash matches the archive contents.
	TrailerStatusVerified
	// TrailerStatusInvalid means the candidate hash does not match the archive contents.
	TrailerStatusInvalid
	// TrailerStatusFailed means trailer verification could not complete due to an error.
	TrailerStatusFailed
)

// ReaderOptions configures archive decoding and format interpretation.
type ReaderOptions struct {
	// SealedKey enables sealed archive decode when set.
	// Nil keeps standard plain PBO read behavior.
	SealedKey *SealedKey `json:"sealed_key,omitempty" yaml:"sealed_key,omitempty"`
	// TrailerMode controls optional PBO SHA1 trailer detection after decoding.
	// Auto is the default and detects a structurally plausible decoded trailer
	// without hashing it during open.
	TrailerMode TrailerMode `json:"trailer_mode,omitempty" yaml:"trailer_mode,omitempty"`
	// OffsetMode controls whether stored index offsets are used.
	OffsetMode OffsetMode `json:"offset_mode,omitempty" yaml:"offset_mode,omitempty"`
	// Limits bounds parser memory and metadata growth; zero fields use documented defaults.
	Limits ReaderLimits `json:"limits,omitzero" yaml:"limits,omitempty"`
}

// ReaderLimits sets defensive parser limits. Zero or negative fields use defaults:
// 16 MiB per header section, 1 MiB per header field, 512 bytes per entry name,
// 65,536 header properties, and 1,048,576 entries.
// Callers handling unusual archives may raise these values.
type ReaderLimits struct {
	// MaxHeaderSectionBytes limits all property key/value bytes, including NUL terminators.
	MaxHeaderSectionBytes int64 `json:"max_header_section_bytes,omitempty" yaml:"max_header_section_bytes,omitempty"`
	// MaxHeaderFieldBytes limits an individual property key or value, excluding its NUL terminator.
	MaxHeaderFieldBytes int `json:"max_header_field_bytes,omitempty" yaml:"max_header_field_bytes,omitempty"`
	// MaxEntryNameBytes limits an entry path, excluding its NUL terminator; default is maxNameLen.
	MaxEntryNameBytes int `json:"max_entry_name_bytes,omitempty" yaml:"max_entry_name_bytes,omitempty"`
	// MaxHeaderProperties limits the number of named header properties.
	MaxHeaderProperties int `json:"max_header_properties,omitempty" yaml:"max_header_properties,omitempty"`
	// MaxEntries limits the number of index records.
	MaxEntries int `json:"max_entries,omitempty" yaml:"max_entries,omitempty"`
}

// ExtractOptions configures Extract behavior.
type ExtractOptions struct {
	// OnEntryDone is called after one entry is written successfully to disk.
	OnEntryDone func(entry EntryInfo, written int64, outputPath string) `json:"-" yaml:"-"`
	// FileMode controls output file creation policy.
	FileMode ExtractFileMode `json:"file_mode,omitempty" yaml:"file_mode,omitempty"`
	// Entries limits extraction to selected metadata list; nil means all parsed entries.
	Entries []EntryInfo `json:"-" yaml:"-"`
	// MaxWorkers is the maximum number of extraction workers; zero means GOMAXPROCS.
	// The actual worker count is limited by the number of selected entries.
	MaxWorkers int `json:"max_workers,omitempty" yaml:"max_workers,omitempty"`
	// ContinueOnError keeps extraction running when one or more entries fail.
	// Default false is fail-fast mode.
	ContinueOnError bool `json:"continue_on_error,omitempty" yaml:"continue_on_error,omitempty"`
	// RawNames disables default path sanitization during extract.
	// Colliding output paths are still rejected before writing.
	RawNames bool `json:"raw_names,omitempty" yaml:"raw_names,omitempty"`
	// SkipMetadata disables the default .pbo.json output during full extraction.
	SkipMetadata bool `json:"skip_metadata,omitempty" yaml:"skip_metadata,omitempty"`
}

// ExtractFileMode controls output file open behavior during extraction.
type ExtractFileMode string

// Output file creation policies for extraction.
const (
	// ExtractFileModeAuto first tries create-only, then falls back to truncate for existing files.
	ExtractFileModeAuto ExtractFileMode = "auto"
	// ExtractFileModeOverwriteSmart rewrites files in place and truncates only when existing file is larger.
	ExtractFileModeOverwriteSmart ExtractFileMode = "overwrite_smart"
	// ExtractFileModeTruncate opens existing files with truncate and creates missing files.
	ExtractFileModeTruncate ExtractFileMode = "truncate"
	// ExtractFileModeCreateOnly creates files only when absent and fails on existing files.
	ExtractFileModeCreateOnly ExtractFileMode = "create_only"
)

// applyDefaults fills zero-valued pack options with defaults.
func (opts *PackOptions) applyDefaults() {
	if opts.WriterBufferSize < 4096 {
		opts.WriterBufferSize = DefaultWriteBuffer
	}

	if opts.MinCompressSize == 0 && (!opts.Compress || len(opts.CompressRules) > 0) {
		opts.MinCompressSize = DefaultMinCompressSize
	}

	if opts.MaxCompressSize == 0 || (opts.MinCompressSize > 0 && opts.MaxCompressSize <= opts.MinCompressSize) {
		opts.MaxCompressSize = DefaultMaxCompressSize
	}

	if opts.CompressMatcherOptions == (pathrules.MatcherOptions{}) {
		opts.CompressMatcherOptions = pathrules.MatcherOptions{
			CaseInsensitive: true,
			DefaultAction:   pathrules.ActionExclude,
		}
	}

	if opts.CompressMatcherOptions.DefaultAction == pathrules.ActionUnknown {
		opts.CompressMatcherOptions.DefaultAction = pathrules.ActionExclude
	}
}

// applyDefaults fills zero-valued reader options with defaults.
func (opts *ReaderOptions) applyDefaults() {
	if opts.OffsetMode == "" {
		opts.OffsetMode = OffsetModeSequential
	}

	if opts.TrailerMode == "" {
		opts.TrailerMode = TrailerModeAuto
	}

	opts.Limits.applyDefaults()
}

// applyDefaults fills zero or negative parser limits with defensive defaults.
func (limits *ReaderLimits) applyDefaults() {
	if limits.MaxHeaderSectionBytes <= 0 {
		limits.MaxHeaderSectionBytes = defaultMaxHeaderSectionBytes
	}

	if limits.MaxHeaderFieldBytes <= 0 {
		limits.MaxHeaderFieldBytes = defaultMaxHeaderFieldBytes
	}

	if limits.MaxEntryNameBytes <= 0 {
		limits.MaxEntryNameBytes = maxNameLen
	}

	if limits.MaxHeaderProperties <= 0 {
		limits.MaxHeaderProperties = defaultMaxHeaderProperties
	}

	if limits.MaxEntries <= 0 {
		limits.MaxEntries = defaultMaxEntries
	}
}

// applyDefaults fills zero-valued edit options with defaults.
func (opts *EditOptions) applyDefaults() {
	opts.PackOptions.applyDefaults()

	if opts.BackupKeep < 0 {
		opts.BackupKeep = 0
	}
}

// String returns the trailer status name.
func (s TrailerStatus) String() string {
	switch s {
	case TrailerStatusAbsent:
		return "absent"

	case TrailerStatusCandidate:
		return "candidate"

	case TrailerStatusVerifying:
		return "verifying"

	case TrailerStatusVerified:
		return "verified"

	case TrailerStatusInvalid:
		return "invalid"

	case TrailerStatusFailed:
		return "failed"

	default:
		return "unknown"
	}
}
