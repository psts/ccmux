package buscontext

import (
	"strings"
	"testing"
)

// A session that may drive its repo's dev server is told so in every form
// the lists go out in, the shortest included, and a session that may not
// (a builder, a role agent, a planner) is told nothing of it.
func TestDevServerLinesAreInEveryForm(t *testing.T) {
	var sessions []Session
	for i := 0; i < 12; i++ {
		sessions = append(sessions, Session{Name: "repo-" + string(rune('a'+i)), RepoPath: "/r/x", Owns: strings.Repeat("owns a lot ", 12), Status: "live"})
	}
	agents := []Agent{{Name: "radar", Description: strings.Repeat("reads things ", 10)}}
	may := Reader{Self: "repo-a", Main: true, DevServer: true}
	const tool, never = "dev_server tool", "in the background"

	whole := Paragraph(may, sessions, "/shared", agents)
	if !strings.Contains(whole, devServerFull) || !strings.Contains(whole, "keeps running when your session restarts") || !strings.Contains(whole, ".ccmux/dev-command") {
		t.Errorf("the whole paragraph lacks the dev server lines:\n%s", whole)
	}
	for _, room := range []int{len(whole), 3000, 1500, 700, 300, 50} {
		got := Fit(may, sessions, "/shared", agents, room)
		if !strings.Contains(got, tool) || !strings.Contains(got, never) {
			t.Errorf("with room for %d the dev server line is gone:\n%s", room, got)
		}
	}
	if got := Section(may, sessions, "/shared", agents); !strings.Contains(got, tool) || !strings.Contains(got, ".ccmux/dev-command") {
		t.Errorf("list_peers does not say it:\n%s", got)
	}
	for _, r := range []Reader{{Self: "repo-a"}, {Agent: true}, {Self: "repo-a", Planner: true}} {
		for _, text := range []string{Paragraph(r, sessions, "/shared", agents), Fit(r, sessions, "/shared", agents, 300), Section(r, sessions, "/shared", agents)} {
			if strings.Contains(text, "dev_server") || strings.Contains(text, "DEV SERVER") {
				t.Errorf("a reader that may not drive the dev server (%+v) was told of it:\n%s", r, text)
			}
		}
	}
}

// The lines must leave the raised cap's room to the lists they share it
// with: they are a fixed cost of a few hundred characters, not a list.
func TestDevServerLinesAreShort(t *testing.T) {
	if n := len(devServerFull); n > 400 {
		t.Errorf("the full lines are %d chars", n)
	}
	if n := len(devServerShort); n > 170 {
		t.Errorf("the short line is %d chars", n)
	}
}
