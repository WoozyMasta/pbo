// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import "github.com/woozymasta/pathrules"

// IsCompressed reports whether the entry payload uses compressed storage.
func (entry *EntryInfo) IsCompressed() bool {
	return entry.MimeType == MimeCompress ||
		(entry.OriginalSize != 0 && entry.DataSize < entry.OriginalSize)
}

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
