package cli

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// textWriter writes text for a terminal. Recorded steps contain text that
// agents chose, such as command lines and model names, so characters that
// could control the terminal or disguise other text are written as escape
// sequences.
type textWriter struct {
	io.Writer
}

func (w textWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.Writer, escapeHidden(string(p), "\n\t")); err != nil {
		return 0, err
	}
	return len(p), nil
}

// machineWriter returns the writer for output that programs read, which is
// written unchanged.
func machineWriter(w io.Writer) io.Writer {
	if t, ok := w.(textWriter); ok {
		return t.Writer
	}
	return w
}

// oneLine escapes the characters that would end the cell or the line of a
// table, along with hidden ones.
func oneLine(s string) string {
	return escapeHidden(s, "")
}

func escapeHidden(s, keep string) string {
	hidden := func(r rune) bool { return isHidden(r) && !strings.ContainsRune(keep, r) }
	if utf8.ValidString(s) && !strings.ContainsFunc(s, hidden) {
		return s
	}
	var b strings.Builder
	for i, r := range s {
		switch {
		case r == utf8.RuneError && !strings.HasPrefix(s[i:], string(utf8.RuneError)):
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case !hidden(r):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r > 0xffff:
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// isHidden reports whether a terminal does not show the character as such:
// control and format characters, including bidirectional overrides and
// zero-width spaces, line separators, blank letters, and variation selectors
// other than the one of emoji.
func isHidden(r rune) bool {
	switch {
	case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp):
		return true
	case r == 0x115f, r == 0x1160, r == 0x3164, r == 0xffa0:
		return true
	default:
		return r >= 0xfe00 && r <= 0xfe0e || r >= 0xe0100 && r <= 0xe01ef
	}
}
