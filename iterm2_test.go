package termimg

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseITerm2CellSize(t *testing.T) {
	tests := []struct {
		name       string
		response   string
		wantWidth  float64
		wantHeight float64
		wantScale  float64
		wantOK     bool
	}{
		{
			name:       "height comes before width",
			response:   "\x1b]1337;ReportCellSize=17.50;8.00;2.0\x1b\\",
			wantWidth:  8,
			wantHeight: 17.5,
			wantScale:  2,
			wantOK:     true,
		},
		{
			name:       "BEL terminated",
			response:   "\x1b]1337;ReportCellSize=20;10;1.0\x07",
			wantWidth:  10,
			wantHeight: 20,
			wantScale:  1,
			wantOK:     true,
		},
		{
			name:       "older reply without scale",
			response:   "\x1b]1337;ReportCellSize=17.50;8.00\x1b\\",
			wantWidth:  8,
			wantHeight: 17.5,
			wantScale:  1,
			wantOK:     true,
		},
		{name: "unrelated reply", response: "\x1b[?62;4c"},
		{name: "reply cut before the scale", response: "\x1b]1337;ReportCellSize=17.50;8.00"},
		{name: "empty value", response: "\x1b]1337;ReportCellSize=\x1b\\"},
		{name: "single value", response: "\x1b]1337;ReportCellSize=17.5\x1b\\"},
		{name: "too many values", response: "\x1b]1337;ReportCellSize=1;2;3;4\x1b\\"},
		{name: "not a number", response: "\x1b]1337;ReportCellSize=abc;8.00;2.0\x1b\\"},
		{name: "zero size", response: "\x1b]1337;ReportCellSize=0;8.00;2.0\x1b\\"},
		{name: "negative size", response: "\x1b]1337;ReportCellSize=17.5;-8;2.0\x1b\\"},
		{name: "NaN size", response: "\x1b]1337;ReportCellSize=NaN;8.00;2.0\x1b\\"},
		{name: "infinite size", response: "\x1b]1337;ReportCellSize=17.5;+Inf;2.0\x1b\\"},
		{name: "infinite scale", response: "\x1b]1337;ReportCellSize=17.5;8.00;Inf\x1b\\"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			width, height, scale, ok := parseITerm2CellSize(tt.response)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantWidth, width)
			assert.Equal(t, tt.wantHeight, height)
			assert.Equal(t, tt.wantScale, scale)
		})
	}
}

func TestITerm2CellSizeInPixels(t *testing.T) {
	width, height := iterm2CellSizeInPixels(8, 17.5, 2)
	assert.Equal(t, 16, width)
	assert.Equal(t, 35, height)

	width, height = iterm2CellSizeInPixels(8, 17.5, 1)
	assert.Equal(t, 8, width)
	assert.Equal(t, 18, height)
}
