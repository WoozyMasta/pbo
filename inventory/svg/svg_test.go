// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package svg_test

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/woozymasta/pbo/inventory"
	"github.com/woozymasta/pbo/inventory/svg"
)

// closedWriter simulates a destination that rejects all writes.
type closedWriter struct{}

// TestWriteSVG renders the inventory overview, source links, EBOs, and prefix tree.
func TestWriteSVG(t *testing.T) {
	t.Parallel()

	var tree inventory.Tree

	tree.Add("DayZ | AppID 221100", inventory.Catalog{
		Archives: []inventory.Archive{
			{
				Prefix:       "DZ/Game",
				RelativePath: "game.pbo",
				Kind:         inventory.KindPBO,
				Origin:       inventory.OriginGame,
				SizeBytes:    4 << 20,
			},
			{
				RelativePath: "worlds.ebo",
				Kind:         inventory.KindEBO,
				SizeBytes:    1 << 20,
			},
		},
	})
	tree.Add("Sample Mod | Workshop 3843857672", inventory.Catalog{
		Archives: []inventory.Archive{
			{
				Prefix:       "DZ/Game",
				RelativePath: "sample.pbo",
				Kind:         inventory.KindPBO,
				Origin:       inventory.OriginMod,
				SizeBytes:    2 << 20,
				FSShadowing:  true,
			},
		},
	})

	var output bytes.Buffer

	if err := svg.WriteSVG(&output, &tree, svg.Options{}); err != nil {
		t.Fatal(err)
	}

	var document any

	if err := xml.Unmarshal(output.Bytes(), &document); err != nil {
		t.Fatalf("invalid SVG XML: %v", err)
	}

	for _, want := range []string{
		"6.0 MiB",
		"1 EBO (1.0 MiB)",
		"1 without prefix (1.0 MiB)",
		"https://store.steampowered.com/app/221100/",
		"https://steamcommunity.com/sharedfiles/filedetails/?id=3843857672",
		"PBO prefix tree",
		"/ [2 PBO | 1 EBO]",
		"Game PBO",
		"EBO",
		"Mod PBO",
		"fsShadowing",
		"game-box",
		"ebo-box",
		"mod-box",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("SVG is missing %q", want)
		}
	}

	output.Reset()

	if err := svg.WriteSVG(&output, &tree, svg.Options{Prefix: `dz\game`}); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(output.String(), "DZ/Game [2 PBO]") {
		t.Fatal("case-insensitive subtree rendering did not select DZ/Game")
	}
}

// TestWriteSVGAudit renders per-prefix duplicate and override tables.
func TestWriteSVGAudit(t *testing.T) {
	t.Parallel()

	var tree inventory.Tree

	tree.Add("DayZ | AppID 221100", inventory.Catalog{
		Archives: []inventory.Archive{
			{
				Path:         "game.pbo",
				Prefix:       "anims/workspaces/player",
				RelativePath: "game.pbo",
				Origin:       inventory.OriginGame,
				SizeBytes:    4 << 20,
			},
		},
	})
	tree.Add("Sample Mod | Workshop 3843857672", inventory.Catalog{
		Archives: []inventory.Archive{
			{
				Path:         "override.pbo",
				Prefix:       "anims/workspaces/player/player_main",
				RelativePath: "override.pbo",
				Origin:       inventory.OriginMod,
				SizeBytes:    2 << 20,
			},
			{
				Path:         "first.pbo",
				Prefix:       "same",
				RelativePath: "first.pbo",
				Origin:       inventory.OriginMod,
			},
		},
	})
	tree.Add("Other Mod | Workshop 3843857673", inventory.Catalog{
		Archives: []inventory.Archive{
			{
				Path:         "second.pbo",
				Prefix:       "SAME",
				RelativePath: "second.pbo",
				Origin:       inventory.OriginMod,
			},
		},
	})

	var output bytes.Buffer

	if err := svg.WriteSVG(&output, &tree, svg.Options{}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"Duplicate prefix: same",
		"Overriding prefix: anims/workspaces/player/player_main",
		"Source",
		"ID",
		"PBO",
		"Size",
		"first.pbo",
		"second.pbo",
		"override.pbo",
		"https://steamcommunity.com/sharedfiles/filedetails/?id=3843857672",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("SVG audit is missing %q", want)
		}
	}
}

// TestWriteSVGErrors checks invalid options and writer failures.
func TestWriteSVGErrors(t *testing.T) {
	t.Parallel()

	var tree inventory.Tree

	tests := []struct {
		name string
		w    io.Writer
		opts svg.Options
		want error
	}{
		{
			name: "missing prefix",
			w:    io.Discard,
			opts: svg.Options{Prefix: "missing"},
			want: fs.ErrNotExist,
		},
		{
			name: "negative depth",
			w:    io.Discard,
			opts: svg.Options{MaxDepth: -1},
			want: fs.ErrInvalid,
		},
		{
			name: "closed writer",
			w:    closedWriter{},
			want: io.ErrClosedPipe,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if err := svg.WriteSVG(test.w, &tree, test.opts); !errors.Is(err, test.want) {
				t.Fatalf("WriteSVG error = %v, want %v", err, test.want)
			}
		})
	}
}

// Write always reports a closed-pipe error for failure-path tests.
func (closedWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}
