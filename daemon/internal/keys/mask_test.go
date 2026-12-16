package keys

import (
	"bytes"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
)

func kv(pairs ...string) []store.KeyValue {
	var out []store.KeyValue
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, store.KeyValue{Name: pairs[i], Value: store.Secret(pairs[i+1])})
	}
	return out
}

// masked runs text through a masker in the given pieces.
func masked(t *testing.T, values []store.KeyValue, pieces ...string) string {
	t.Helper()
	var out bytes.Buffer
	m := NewMasker(&out, values)
	for _, p := range pieces {
		if n, err := m.Write([]byte(p)); err != nil || n != len(p) {
			t.Fatalf("Write(%q) = %d, %v", p, n, err)
		}
	}
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestMaskerReplacesAValueWhereverTheReadsSplitIt(t *testing.T) {
	values := kv("A", "secret-value-1", "B", "other\nsecret", "SHORT", "abc1234")
	text := "x secret-value-1 y\x00\xff other\nsecret abc1234 secret-value- secret-value-1secret-value-1"
	want := "x [A] y\x00\xff [B] abc1234 secret-value- [A][A]"
	for i := 0; i <= len(text); i++ {
		for j := i; j <= len(text); j++ {
			if got := masked(t, values, text[:i], text[i:j], text[j:]); got != want {
				t.Fatalf("split at %d and %d: %q, want %q", i, j, got, want)
			}
		}
	}
	if got := masked(t, values, strings.Split(text, "")...); got != want {
		t.Fatalf("byte by byte: %q", got)
	}
}

// Output must not wait for more than what could still be a value.
func TestMaskerHoldsBackOnlyTheStartOfAValue(t *testing.T) {
	var out bytes.Buffer
	m := NewMasker(&out, kv("A", "secret-value-1"))
	for _, step := range []struct{ in, out string }{
		{"Continue? [y/N] ", "Continue? [y/N] "}, {"a sec", "a "}, {"ond", "second"}, {" secret-value-", " "}, {"1", "[A]"}, {"!", "!"},
	} {
		out.Reset()
		if _, err := m.Write([]byte(step.in)); err != nil {
			t.Fatal(err)
		}
		if out.String() != step.out {
			t.Fatalf("after %q: %q went out, want %q", step.in, out.String(), step.out)
		}
	}
}

// Values that share text: the longer one is named where it is there whole,
// and no tail of one is left beside the other's name.
func TestMaskerWithValuesThatOverlap(t *testing.T) {
	values := kv("A", "secretkey", "LONG", "secretkey-and-more", "TAIL", "more12345")
	for text, want := range map[string]string{
		"secretkey":                  "[A]",
		"secretkey-and-more":         "[LONG]",
		"secretkey-and-mor":          "[A]-and-mor",
		"secretkey-and-more12345 ok": "[LONG] ok",
	} {
		if got := masked(t, values, text); got != want {
			t.Errorf("%q whole = %q, want %q", text, got, want)
		}
		if got := masked(t, values, strings.Split(text, "")...); got != want {
			t.Errorf("%q byte by byte = %q, want %q", text, got, want)
		}
	}
	// A value made of itself never makes the masker hold the whole output.
	var out bytes.Buffer
	m := NewMasker(&out, kv("R", "aaaaaaaa"))
	for range 1000 {
		_, _ = m.Write([]byte("aaaa"))
	}
	if len(m.buf) >= 8 || out.String() != "[R]" {
		t.Fatalf("held %d bytes, wrote %q", len(m.buf), out.String())
	}
}

// Whatever the text and the splits: no value is ever in what went out, and
// what is in no value went out unchanged.
func TestMaskerOnRandomText(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	word := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = "ab"[r.Intn(2)]
		}
		return string(b)
	}
	mark := regexp.MustCompile(`(\[[XY]\])+`)
	for range 3000 {
		values := kv("X", word(8+r.Intn(3)), "Y", word(8+r.Intn(3)))
		text := word(r.Intn(60))
		var pieces []string
		for rest := text; rest != ""; {
			n := 1 + r.Intn(len(rest))
			pieces, rest = append(pieces, rest[:n]), rest[n:]
		}
		got := masked(t, values, pieces...)
		for _, v := range values {
			if strings.Contains(got, string(v.Value)) {
				t.Fatalf("%q with %q: %q holds a value", text, v.Name, got)
			}
		}
		want := mark.ReplaceAllString(masked(t, values, text), "#")
		if mark.ReplaceAllString(got, "#") != want {
			t.Fatalf("pieces %q: %q, whole: %q", pieces, got, want)
		}
	}
}

func TestLoggedCommand(t *testing.T) {
	values := kv("A", "secret-value-1", "PORT", "3000", "NONE", "")
	for in, want := range map[string]string{
		"npm run\n  test": "npm run test",
		"curl -H 'x: secret-value-1' localhost:3000": "curl -H 'x: [A]' localhost:[PORT]",
	} {
		if got := LoggedCommand(in, values); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	// The cut comes after the replacing: a value over the edge leaves no piece.
	for pad := 180; pad < 205; pad++ {
		got := LoggedCommand(strings.Repeat("x", pad)+"secret-value-1", values)
		if strings.Contains(got, "sec") || len([]rune(got)) > maxCommand {
			t.Fatalf("pad %d: %q", pad, got)
		}
	}
}
