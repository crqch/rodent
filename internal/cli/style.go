package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

// palette emits ANSI SGR sequences only when color is enabled.
type palette struct{ on bool }

func (p palette) sgr(code, s string) string {
	if !p.on || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}
func (p palette) bold(s string) string       { return p.sgr("1", s) }
func (p palette) dim(s string) string        { return p.sgr("2", s) }
func (p palette) dimBold(s string) string    { return p.sgr("1;2", s) }
func (p palette) red(s string) string        { return p.sgr("31", s) }
func (p palette) green(s string) string      { return p.sgr("32", s) }
func (p palette) yellow(s string) string     { return p.sgr("33", s) }
func (p palette) blue(s string) string       { return p.sgr("34", s) }
func (p palette) magenta(s string) string    { return p.sgr("35", s) }
func (p palette) cyan(s string) string       { return p.sgr("36", s) }
func (p palette) gray(s string) string       { return p.sgr("90", s) }
func (p palette) redBold(s string) string    { return p.sgr("1;31", s) }
func (p palette) greenBold(s string) string  { return p.sgr("1;32", s) }
func (p palette) yellowBold(s string) string { return p.sgr("1;33", s) }
func (p palette) cyanBold(s string) string   { return p.sgr("1;36", s) }

func colorEnabled(out io.Writer, noColor, forceColor bool) bool {
	if forceColor {
		return true
	}
	if noColor {
		return false
	}
	if _, ok := os.LookupEnv("NO_COLOR"); ok {
		return false
	}
	f, ok := out.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// visibleWidth counts runes excluding ANSI CSI escape sequences.
func visibleWidth(s string) int {
	n := 0
	inEsc := false
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			inEsc = true
			i++
			continue
		}
		if inEsc {
			if (s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z') {
				inEsc = false
			}
			i++
			continue
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		n++
	}
	return n
}

func padRight(s string, width int) string {
	n := width - visibleWidth(s)
	if n <= 0 {
		return s
	}
	return s + strings.Repeat(" ", n)
}

func padLeft(s string, width int) string {
	n := width - visibleWidth(s)
	if n <= 0 {
		return s
	}
	return strings.Repeat(" ", n) + s
}

type column struct {
	header string
	right  bool
}

// printTable renders an aligned, ANSI-aware table. The last column is never
// right-padded, and fully empty trailing cells are trimmed.
func printTable(w io.Writer, pal palette, cols []column, rows [][]string) {
	printTableIndented(w, pal, cols, rows, "")
}

func printTableIndented(w io.Writer, pal palette, cols []column, rows [][]string, indent string) {
	widths := make([]int, len(cols))
	for i, c := range cols {
		widths[i] = visibleWidth(c.header)
	}
	for _, row := range rows {
		for i := 0; i < len(cols) && i < len(row); i++ {
			if n := visibleWidth(row[i]); n > widths[i] {
				widths[i] = n
			}
		}
	}
	var hb strings.Builder
	for i, c := range cols {
		cell := pal.dimBold(c.header)
		if i < len(cols)-1 {
			if c.right {
				hb.WriteString(padLeft(cell, widths[i]))
			} else {
				hb.WriteString(padRight(cell, widths[i]))
			}
			hb.WriteString("  ")
		} else {
			hb.WriteString(cell)
		}
	}
	fmt.Fprintln(w, indent+strings.TrimRight(hb.String(), " "))
	for _, row := range rows {
		var b strings.Builder
		last := len(cols) - 1
		for last > 0 {
			if last < len(row) && row[last] != "" {
				break
			}
			last--
		}
		for i := 0; i <= last; i++ {
			cell := ""
			if i < len(row) {
				cell = row[i]
			}
			if i == last {
				b.WriteString(cell)
				break
			}
			if cols[i].right {
				b.WriteString(padLeft(cell, widths[i]))
			} else {
				b.WriteString(padRight(cell, widths[i]))
			}
			b.WriteString("  ")
		}
		fmt.Fprintln(w, indent+strings.TrimRight(b.String(), " "))
	}
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func humanBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
	}
}

func shortAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
