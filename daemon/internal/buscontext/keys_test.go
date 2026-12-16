package buscontext

import (
	"strings"
	"testing"
)

func TestKeysAreToldByNameWithHowToUseThem(t *testing.T) {
	sessions, shared, agents := fitWindow()
	r := Reader{Self: "repo-2", CanUseKeys: true, Keys: []Key{{Name: "STRIPE_KEY", Note: "Test mode"}, {Name: "GITHUB_TOKEN"}}}
	p := Paragraph(r, sessions, shared, agents)
	for _, want := range []string{"- STRIPE_KEY: Test mode\n- GITHUB_TOKEN\n", "ccmuxd with-keys NAME -- sh -c '", "Never print a value or save it in a file", "with-keys -list", "best kept as a key", ".env works too"} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %q:\n%s", want, p)
		}
	}
	if s := Section(r, sessions, shared, agents); !strings.Contains(s, "- STRIPE_KEY: Test mode\n") {
		t.Errorf("list_peers leaves the keys out:\n%s", s)
	}
	// A session in no window has its repo's keys and the ones everywhere.
	if p := Paragraph(r, nil, "", nil); !strings.HasPrefix(p, "\n\nKEYS") {
		t.Errorf("keys alone:\n%s", p)
	}
	// No keys: not a word of them. No command either: secrets go in .env.
	none := Reader{Self: "repo-2"}
	for _, text := range []string{Paragraph(none, sessions, shared, agents), Section(none, sessions, shared, agents), Fit(none, sessions, shared, agents, 0)} {
		if strings.Contains(text, "KEYS") || strings.Contains(text, "with-keys") {
			t.Errorf("no keys, yet:\n%s", text)
		}
	}
	if p := Paragraph(none, sessions, shared, nil); !strings.Contains(p, "Secrets go in .env") {
		t.Errorf("without the command .env is the place:\n%s", p)
	}
}

// Every form names every key and says how one is used; what each is for
// goes before the names do.
func TestFitKeepsTheKeysNames(t *testing.T) {
	sessions, shared, agents := fitWindow()
	r := Reader{Self: "repo-2", CanUseKeys: true, Keys: []Key{{Name: "STRIPE_KEY", Note: "Test mode"}, {Name: "GITHUB_TOKEN", Note: "Reads code"}}}
	notes := map[bool]bool{}
	for room := len(Paragraph(r, sessions, shared, agents)); room >= 0; room -= 11 {
		got := Fit(r, sessions, shared, agents, room)
		for _, want := range []string{"STRIPE_KEY", "GITHUB_TOKEN", "ccmuxd with-keys NAME -- sh -c", "Never print a value"} {
			if !strings.Contains(got, want) {
				t.Fatalf("room %d: no %q:\n%s", room, want, got)
			}
		}
		notes[strings.Contains(got, "Test mode")] = true
	}
	if len(notes) != 2 {
		t.Fatalf("the walk must pass forms with and without notes: %v", notes)
	}
}

// A key that asks a person first says so in every form, also the shortest.
func TestAKeyThatAsksSaysSoInEveryForm(t *testing.T) {
	sessions, shared, agents := fitWindow()
	r := Reader{Self: "repo-2", CanUseKeys: true, Keys: []Key{{Name: "PROD", Note: "Live", Ask: true}, {Name: "TEST"}}}
	for room := len(Paragraph(r, sessions, shared, agents)); room >= 0; room -= 50 {
		got := Fit(r, sessions, shared, agents, room)
		if !strings.Contains(got, "PROD (asks a person first)") || strings.Contains(got, "TEST (asks") {
			t.Fatalf("room %d:\n%s", room, got)
		}
	}
	if s := Section(r, sessions, shared, agents); !strings.Contains(s, "- PROD (asks a person first): Live\n") {
		t.Errorf("list_peers:\n%s", s)
	}
}
