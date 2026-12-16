package keys

import (
	"bytes"
	"io"
	"sort"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// MinMasked is the shortest value that is looked for in a program's output
// and in memory notes. A shorter one ("1", "true") is in ordinary text.
const MinMasked = 8

// maxCommand is how much of a command the use log keeps.
const maxCommand = 200

// span is a stretch of text that one or more values cover, and the longest
// of those, whose name stands in for it. done: its name was written already.
type span struct {
	start, end int
	name       string
	length     int
	done       bool
}

// spansOf finds every value in text, and joins the ones that overlap, so no
// piece of one is left over beside another's name.
func spansOf(text []byte, values []store.KeyValue, also ...span) []span {
	all := also
	for _, v := range values {
		val := []byte(v.Value)
		if len(val) == 0 {
			continue
		}
		for from := 0; ; {
			i := bytes.Index(text[from:], val)
			if i < 0 {
				break
			}
			all = append(all, span{start: from + i, end: from + i + len(val), name: v.Name, length: len(val)})
			from += i + 1
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].start < all[j].start })
	var out []span
	for _, s := range all {
		if n := len(out); n > 0 && s.start < out[n-1].end {
			out[n-1] = out[n-1].join(s)
		} else {
			out = append(out, s)
		}
	}
	return out
}

func (a span) join(b span) span {
	if b.length > a.length {
		a.name, a.length = b.name, b.length
	}
	a.end, a.done = max(a.end, b.end), a.done || b.done
	return a
}

// withoutValues is a text with every stored value in it, however short, replaced by
// its name.
func withoutValues(text string, values []store.KeyValue) string {
	var b strings.Builder
	pos := 0
	for _, s := range spansOf([]byte(text), values) {
		b.WriteString(text[pos:s.start] + "[" + s.name + "]")
		pos = s.end
	}
	b.WriteString(text[pos:])
	return b.String()
}

// LoggedCommand is a command as the use log keeps it: no stored value in it,
// on one line, and then cut.
func LoggedCommand(command string, values []store.KeyValue) string {
	line := []rune(strings.Join(strings.Fields(withoutValues(command, values)), " "))
	if len(line) > maxCommand {
		line = append(line[:maxCommand-1], '…')
	}
	return string(line)
}

// Masker copies a program's output to w with each value of MinMasked bytes
// or more replaced by its name in brackets, also one that arrives split
// over several writes. What cannot be the start of a value goes out at
// once; only what can is held back, and Flush lets it go.
type Masker struct {
	w      io.Writer
	values []store.KeyValue
	buf    []byte // held back
	// covered is how much of buf's front is part of a value whose name was
	// written already: held only because another value may start inside it.
	covered int
}

// NewMasker masks these values in what is written to w.
func NewMasker(w io.Writer, values []store.KeyValue) *Masker {
	m := &Masker{w: w}
	for _, v := range values {
		if len(v.Value) >= MinMasked {
			m.values = append(m.values, v)
		}
	}
	return m
}

// Write takes the next piece of the output.
func (m *Masker) Write(p []byte) (int, error) {
	m.buf = append(m.buf, p...)
	if err := m.emit(m.hold()); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush writes what is held back: the output has ended.
func (m *Masker) Flush() error { return m.emit(len(m.buf)) }

// hold is where the held part of buf starts: the first byte from which all
// that follows is the start of a value.
func (m *Masker) hold() int {
	from := len(m.buf)
	for _, v := range m.values {
		val := []byte(v.Value)
		for n := min(len(val)-1, len(m.buf)); n > len(m.buf)-from; n-- {
			if bytes.HasSuffix(m.buf, val[:n]) {
				from = len(m.buf) - n
				break
			}
		}
	}
	return from
}

// emit writes buf up to upto, with the values in it replaced, and keeps the
// rest. A value that runs past upto is named now, and the part of it that
// stays is marked covered.
func (m *Masker) emit(upto int) error {
	if upto == 0 {
		return nil
	}
	var seed []span
	if m.covered > 0 {
		seed = append(seed, span{end: m.covered, done: true})
	}
	var out []byte
	pos := 0
	for _, s := range spansOf(m.buf, m.values, seed...) {
		if s.start >= upto {
			break
		}
		out = append(out, m.buf[pos:s.start]...)
		if !s.done {
			out = append(out, "["+s.name+"]"...)
		}
		pos = s.end
	}
	if pos < upto {
		out = append(out, m.buf[pos:upto]...)
		pos = upto
	}
	m.covered = pos - upto
	m.buf = append(m.buf[:0], m.buf[upto:]...)
	if len(out) == 0 {
		return nil
	}
	_, err := m.w.Write(out)
	return err
}
