package buscontext

import (
	"strings"
	"testing"
)

// A session is told its logins by name in every form, the shortest too,
// with how to get one; and not a word of them when it has none.
func TestLoginsAreToldByNameInEveryForm(t *testing.T) {
	sessions, shared, agents := fitWindow()
	r := Reader{Self: "repo-2", Logins: []Login{{Name: "myheritage", Site: "www.myheritage.se"}, {Name: "bank", Site: "bank.example.com", Ask: true}}}
	for room := len(Paragraph(r, sessions, shared, agents)); room >= 0; room -= 50 {
		got := Fit(r, sessions, shared, agents, room)
		for _, want := range []string{"LOGINS", "myheritage, bank (asks a person first)", "login tool (action use, name)", "never ask for or type a password"} {
			if !strings.Contains(got, want) {
				t.Fatalf("room %d: no %q:\n%s", room, want, got)
			}
		}
	}
	if s := Section(r, sessions, shared, agents); !strings.Contains(s, "- myheritage: www.myheritage.se\n- bank (asks a person first): bank.example.com\n") {
		t.Errorf("list_peers leaves the logins out:\n%s", s)
	}
	none := Reader{Self: "repo-2"}
	for _, text := range []string{Paragraph(none, sessions, shared, agents), Section(none, sessions, shared, agents), Fit(none, sessions, shared, agents, 0)} {
		if strings.Contains(text, "LOGINS") || strings.Contains(text, "login tool") {
			t.Errorf("no logins, yet:\n%s", text)
		}
	}
}
