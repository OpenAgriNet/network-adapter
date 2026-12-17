package telemetry

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestCutToSizeKeepsABodyWithinTheLimit(t *testing.T) {
	assert.Equal(t, `{"ok":true}`, CutToSize(`{"ok":true}`, 11))
}

func TestCutToSizeCutsALongBodyAndSaysHowMuchWasDropped(t *testing.T) {
	assert.Equal(t, "abcd ...[cut, 6 more bytes]", CutToSize("abcdefghij", 4))
}

func TestCutToSizeNeverSplitsACharacter(t *testing.T) {
	cut := CutToSize(strings.Repeat("₹", 4), 5)
	assert.True(t, utf8.ValidString(cut))
	assert.Equal(t, "₹ ...[cut, 7 more bytes]", cut)
}
