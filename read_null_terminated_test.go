// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bufio"
	"io"
)

// readNullTerminated reads a bounded zero-terminated string for legacy fixture checks.
func readNullTerminated(ra io.ReaderAt, sourceSize, offset int64, maxBytes int, limitErr error) (string, int, error) {
	if offset < 0 || offset >= sourceSize || maxBytes < 0 {
		return "", 0, io.EOF
	}

	if limitErr == nil {
		limitErr = ErrReaderLimitExceeded
	}

	reader := bufio.NewReader(io.NewSectionReader(ra, offset, sourceSize-offset))

	field, err := reader.ReadString(0)
	if err != nil {
		return "", 0, err
	}

	if len(field)-1 > maxBytes {
		return "", 0, limitErr
	}

	return field[:len(field)-1], len(field), nil
}
