package output

import (
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// Theme is prune's palette: the terminal's own 16 colours, so it matches whatever theme you use.
// Colours vanish when output isn't a terminal or NO_COLOR is set.
type Theme struct {
	Accent, Ask, Good, Bad, Dim, Strong lipgloss.Style
}

// NewTheme builds the palette. Without styled, every style leaves its text as it is.
func NewTheme(styled bool) Theme {
	if !styled {
		plain := lipgloss.NewStyle()
		return Theme{plain, plain, plain, plain, plain, plain}
	}
	return Theme{
		Accent: lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		Ask:    lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
		Good:   lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		Bad:    lipgloss.NewStyle().Foreground(lipgloss.Color("1")),
		Dim:    lipgloss.NewStyle().Faint(true),
		Strong: lipgloss.NewStyle().Bold(true),
	}
}

// ThemeFor builds the palette for one writer: styled when it's a terminal that takes colour.
func ThemeFor(w io.Writer) Theme {
	return NewTheme(colorprofile.Detect(w, os.Environ()) >= colorprofile.ANSI)
}

// Pad right-fills s to width visible cells, counting colour codes as nothing.
func Pad(s string, width int) string {
	if gap := width - lipgloss.Width(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

// PadLeft left-fills s to width visible cells.
func PadLeft(s string, width int) string {
	if gap := width - lipgloss.Width(s); gap > 0 {
		return strings.Repeat(" ", gap) + s
	}
	return s
}

// Clip shortens plain text to width cells, ending in an ellipsis.
func Clip(s string, width int) string {
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	if width < 2 {
		return string(r[:max(width, 0)])
	}
	return string(r[:width-1]) + "…"
}

// Plural says how many of something there are.
func Plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}
