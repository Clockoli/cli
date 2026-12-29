package terminalui

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"golang.org/x/term"
	"golang.org/x/text/width"
)

type Tone int

const (
	Success Tone = iota
	Active
	Failure
	Muted
	Working
)

type UI struct {
	out    io.Writer
	ansi   bool
	cells  int
	rows   int
	redraw bool
}

func New(out io.Writer) UI {
	u := UI{out: out, cells: 80}
	if f, ok := out.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		if columns, rows, err := term.GetSize(int(f.Fd())); err == nil && columns > 0 {
			u.cells, u.rows = columns, rows
		}
		family := os.Getenv("TERM")
		windowsANSI := os.Getenv("WT_SESSION") != "" || os.Getenv("ANSICON") != "" || os.Getenv("ConEmuANSI") == "ON"
		u.redraw = family != "dumb" && (runtime.GOOS != "windows" && family != "" || runtime.GOOS == "windows" && windowsANSI)
		u.ansi = u.redraw && os.Getenv("NO_COLOR") == ""
	}
	return u
}

func size(s string) int {
	n := 0
	for _, r := range s {
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			n += 2
		default:
			n++
		}
	}
	return n
}

func (u UI) styled(s, code string) string {
	if !u.ansi {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (u UI) Blank() { fmt.Fprintln(u.out) }

func (u UI) Heading(label string) { fmt.Fprintln(u.out, u.styled(label, "1")) }

func (u UI) Title(label string, tone Tone, status string) {
	marker := u.marker(tone)
	if gap := u.cells - 1 - size(label) - size(marker) - size(status) - 1; gap >= 2 {
		gap = min(gap, 27)
		fmt.Fprintln(u.out, u.styled(label, "1")+strings.Repeat(" ", gap)+u.tint(marker+" "+status, tone))
		return
	}
	u.Heading(label)
	u.Note(tone, status)
}

func (u UI) marker(tone Tone) string {
	if u.ansi {
		return [...]string{"✓", "◌", "!", "·", "●"}[tone]
	}
	return [...]string{"[ok]", "[..]", "[!]", "[-]", "[>>]"}[tone]
}

func (u UI) tint(s string, tone Tone) string {
	return u.styled(s, [...]string{"32", "33", "31", "2", "94"}[tone])
}

func (u UI) Note(tone Tone, value string) {
	marker := u.marker(tone) + " "
	u.write(marker, u.tint(marker, tone), strings.Repeat(" ", size(marker)), value)
}

func (u UI) Field(label, value string) {
	prefix := label + strings.Repeat(" ", max(2, 18-size(label)))
	if size(prefix) > u.cells/2 {
		fmt.Fprintln(u.out, u.tint(label, Muted))
		prefix = "  "
		u.write(prefix, prefix, prefix, value)
		return
	}
	u.write(prefix, u.tint(prefix, Muted), strings.Repeat(" ", size(prefix)), value)
}

func (u UI) Text(value string) { u.write("", "", "", value) }

func (u UI) write(prefix, rendered, indent, value string) {
	column := size(prefix)
	limit := max(1, u.cells-1)
	first := true
	for _, word := range strings.Fields(value) {
		if !first {
			if column+1+size(word) > limit {
				fmt.Fprintln(u.out, rendered)
				rendered, column = indent, size(indent)
			} else {
				rendered += " "
				column++
			}
		}
		for _, r := range word {
			n := size(string(r))
			if column+n > limit && column > size(indent) {
				fmt.Fprintln(u.out, rendered)
				rendered, column = indent, size(indent)
			}
			rendered += string(r)
			column += n
		}
		first = false
	}
	fmt.Fprintln(u.out, rendered)
}

func (u UI) Bar(completed, total int) {
	u.progress(int64(completed), int64(total), fmt.Sprintf("%d / %d", completed, total), 24)
}

// Progress draws a bounded bar with a label in the measurement's own units.
func (u UI) Progress(completed, total int64, count string) {
	u.progress(completed, total, count, 32)
}

func (u UI) progress(completed, total int64, count string, maxWidth int) {
	if total <= 0 || completed < 0 || completed > total {
		return
	}
	cells := min(maxWidth, u.cells-size(count)-4)
	if cells < 3 {
		u.Text(count)
		return
	}
	n := int(float64(completed) / float64(total) * float64(cells))
	full, empty := "#", "-"
	if u.ansi {
		full, empty = "█", "░"
	}
	fmt.Fprintf(u.out, "[%s%s] %s\n", u.tint(strings.Repeat(full, n), Success), u.tint(strings.Repeat(empty, cells-n), Muted), count)
}

// Emphasis uses the terminal foreground for readable labels and values.
func (u UI) Emphasis(value string) {
	if size(value) >= u.cells {
		u.Text(value)
	} else {
		fmt.Fprintln(u.out, u.styled(value, "1"))
	}
}

func (u UI) Countdown(value string) {
	if size(value) >= u.cells {
		u.Text(value)
	} else {
		fmt.Fprintln(u.out, u.styled(value, "1;33"))
	}
}

func (u UI) Meter(done, total int64, tone Tone) {
	if total <= 0 || done < 0 || done > total {
		return
	}
	cells := min(36, u.cells-3)
	if cells < 4 {
		return
	}
	n := int(float64(done) / float64(total) * float64(cells))
	full, empty := "#", "-"
	if u.ansi {
		full, empty = "█", "─"
	}
	fmt.Fprintln(u.out, "["+u.tint(strings.Repeat(full, n), tone)+strings.Repeat(empty, cells-n)+"]")
}

// Scanning animates a rail without assigning a fraction to unknown work.
func (u UI) Scanning(now time.Time) {
	cells := min(36, u.cells-3)
	if cells < 4 {
		return
	}
	at := int(uint64(now.Unix()) % uint64(cells-2))
	fmt.Fprintln(u.out, "["+strings.Repeat("·", at)+u.tint("━━━", Working)+strings.Repeat("·", cells-3-at)+"]")
}

func (u UI) Spinner(label string, now time.Time) {
	frames := []rune("◐◓◑◒")
	mark := string(frames[uint64(now.Unix())%uint64(len(frames))])
	prefix := mark + " "
	u.write(prefix, u.tint(prefix, Working), "  ", label)
}

func (u UI) Stage(label string) func(error) {
	start := time.Now()
	var stop, joined chan struct{}
	if u.ansi && size(label)+12 < u.cells {
		stop, joined = make(chan struct{}), make(chan struct{})
		draw := func(frame rune) {
			fmt.Fprintf(u.out, "\r\x1b[2K%s %s", u.tint(string(frame), Active), label)
		}
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		draw(frames[0])
		go func() {
			defer close(joined)
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for i := 1; ; i++ {
				select {
				case <-stop:
					return
				case <-ticker.C:
					draw(frames[i%len(frames)])
				}
			}
		}()
	} else {
		u.Note(Active, label)
	}
	return func(err error) {
		if stop != nil {
			close(stop)
			<-joined
			fmt.Fprint(u.out, "\r\x1b[2K")
		}
		tone := Success
		if err != nil {
			tone = Failure
		}
		elapsed := fmt.Sprintf("%.1fs", time.Since(start).Seconds())
		marker := u.marker(tone)
		gap := min(44, u.cells-1) - size(marker) - 1 - size(label) - size(elapsed)
		if gap < 2 {
			u.Note(tone, label+" · "+elapsed)
			return
		}
		fmt.Fprintln(u.out, u.tint(marker, tone)+" "+label+strings.Repeat(" ", gap)+u.tint(elapsed, Muted))
	}
}
