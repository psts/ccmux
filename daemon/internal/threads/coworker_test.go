package threads

import (
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

func (r *rig) coworker(repoName, busName, sdk string) store.RunnerSession {
	r.t.Helper()
	sess, err := r.sess.Create(runner.NewSession{
		Cwd: r.repo(repoName), Name: busName, WorkspaceID: "ws-" + repoName,
		Kind: store.SessionCoworker, Model: "sonnet", SDK: sdk,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.svc.NoteMain(sess)
	return sess
}

func TestCoworkerBusNameSlugsAndCollisions(t *testing.T) {
	taken := map[string]bool{}
	isTaken := func(s string) bool { return taken[s] }

	if got := CoworkerBusName("/r/ccmux", "", store.SDKAntigravity, isTaken); got != "ccmux-agy" {
		t.Fatalf("first agy: got %q, want ccmux-agy", got)
	}
	taken["ccmux-agy"] = true
	if got := CoworkerBusName("/r/ccmux", "", store.SDKAntigravity, isTaken); got != "ccmux-agy-2" {
		t.Fatalf("second agy: got %q, want ccmux-agy-2", got)
	}
	taken["ccmux-agy-2"] = true
	if got := CoworkerBusName("/r/ccmux", "", store.SDKAntigravity, isTaken); got != "ccmux-agy-3" {
		t.Fatalf("third agy: got %q, want ccmux-agy-3", got)
	}
	if got := CoworkerBusName("/r/ccmux", "", store.SDKClaude, isTaken); got != "ccmux-claude" {
		t.Fatalf("default claude: got %q, want ccmux-claude", got)
	}
	if got := CoworkerBusName("/r/ccmux", "", store.SDKOpenCode, isTaken); got != "ccmux-opencode" {
		t.Fatalf("first opencode: got %q, want ccmux-opencode", got)
	}
	taken["ccmux-opencode"] = true
	if got := CoworkerBusName("/r/ccmux", "", store.SDKOpenCode, isTaken); got != "ccmux-opencode-2" {
		t.Fatalf("second opencode: got %q, want ccmux-opencode-2", got)
	}
	if got := CoworkerBusName("/r/ccmux", "", store.SDKCodex, isTaken); got != "ccmux-codex" {
		t.Fatalf("first codex: got %q, want ccmux-codex", got)
	}
	taken["ccmux-codex"] = true
	if got := CoworkerBusName("/r/ccmux", "", store.SDKCodex, isTaken); got != "ccmux-codex-2" {
		t.Fatalf("second codex: got %q, want ccmux-codex-2", got)
	}
	if got := CoworkerBusName("/r/ccmux", "ccmux-Design Review!", store.SDKClaude, isTaken); got != "ccmux-design-review" {
		t.Fatalf("prefixed hint: got %q, want ccmux-design-review", got)
	}
	if got := CoworkerBusName("/r/ccmux", "planner", store.SDKClaude, isTaken); got != "ccmux-planner-2" {
		t.Fatalf("planner suffix must stay reserved: got %q, want ccmux-planner-2", got)
	}
	for _, hint := range []string{"for", "for-hq", "ccmux-for-hq", "task", "task-5", "ccmux-task-5"} {
		got := CoworkerBusName("/r/ccmux", hint, store.SDKClaude, isTaken)
		if got == "ccmux-for" || strings.HasPrefix(got, "ccmux-for-") || got == "ccmux-task" || strings.HasPrefix(got, "ccmux-task-") {
			t.Fatalf("reserved prefix leaked for hint %q: got %q", hint, got)
		}
		taken[got] = true
		got2 := CoworkerBusName("/r/ccmux", hint, store.SDKClaude, isTaken)
		if got2 == got || strings.HasPrefix(got2, "ccmux-for-") || strings.HasPrefix(got2, "ccmux-task-") {
			t.Fatalf("reserved prefix or collision on suffix for hint %q: got %q", hint, got2)
		}
	}
}

func TestCoworkerSideHelpersDistinctFromMainAndIsolated(t *testing.T) {
	r := newRig(t)
	main := r.main()
	cw := r.coworker("app", "app-agy", store.SDKAntigravity)
	cw2 := r.coworker("app", "app-agy-2", store.SDKAntigravity)

	// Co-worker naming its own repo is NOT routed to a side helper (so peers delivers to main).
	if _, ok := r.svc.Route(cw.PaneID, "app"); ok {
		t.Fatal("coworker naming its own repo must not route to a side helper")
	}
	// Co-worker naming a sibling coworker is NOT routed to a side helper.
	if _, ok := r.svc.Route(cw.PaneID, "app-agy-2"); ok {
		t.Fatal("coworker naming a sibling must not route to a side helper")
	}

	// Main and co-worker each get their own distinct backend helper.
	mainHelp := r.sideHelper(main, "backend")
	cwHelp := r.sideHelper(cw, "backend")
	if mainHelp.Name != "backend-for-app" || cwHelp.Name != "backend-for-app-agy" {
		t.Fatalf("helper names: main=%q cw=%q", mainHelp.Name, cwHelp.Name)
	}
	if mainHelp.ThreadID == cwHelp.ThreadID {
		t.Fatalf("main and coworker must have separate side threads: %d", mainHelp.ThreadID)
	}
	if cwHelp.SDK != store.SDKAntigravity {
		t.Fatalf("coworker helper inherits SDK: got %q", cwHelp.SDK)
	}

	// Side helper and thread helper both inherit lead.LLMAccount alongside lead.Model.
	orCw, err := r.sess.Create(runner.NewSession{
		Cwd: r.repo("app"), Name: "app-openrouter", WorkspaceID: "ws-app", Kind: store.SessionCoworker,
		Title: "openrouter", SDK: store.SDKClaude, LLMAccount: "openrouter", Model: "deepseek/deepseek-r1",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.svc.NoteMain(orCw)
	orSideHelp := r.sideHelper(orCw, "backend")
	if orSideHelp.LLMAccount != "openrouter" || orSideHelp.Model != "deepseek/deepseek-r1" {
		t.Fatalf("side helper did not inherit LLMAccount/Model: %+v", orSideHelp)
	}
	th, _, err := r.svc.Create(New{WorkspaceID: "ws-app", Title: "OR thread", SDK: store.SDKClaude, LLMAccount: "openrouter", Model: "deepseek/deepseek-r1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.StartHelper(th.ID, r.repo("backend")); err != nil {
		t.Fatal(err)
	}
	thRows, _ := r.st.ThreadMembers(th.ID)
	var thHelp store.RunnerSession
	for _, s := range thRows {
		if s.Role == store.RoleHelper {
			thHelp = s
		}
	}
	if thHelp.LLMAccount != "openrouter" || thHelp.Model != "deepseek/deepseek-r1" {
		t.Fatalf("thread helper did not inherit LLMAccount/Model: %+v", thHelp)
	}

	// Co-worker's helper naming "app" routes back to the co-worker's pane, never main's.
	back, ok := r.svc.Route(cwHelp.PaneID, "app")
	if !ok || back.Pane != cw.PaneID {
		t.Fatalf("helper -> app should reach coworker pane %s: %+v %v", cw.PaneID, back, ok)
	}
	if brief := r.svc.Brief(cwHelp); !strings.Contains(brief, "co-worker session of app") {
		t.Fatalf("coworker helper brief:\n%s", brief)
	}

	// MainMovedOn on lead stands down ONLY main's helpers, never sibling coworkers or their helpers.
	r.svc.MainMovedOn(main.ID, "started a new conversation")
	if r.row(mainHelp.ID).Wanted != store.SessionDone {
		t.Fatal("main's helper should be stood down")
	}
	if r.row(cw.ID).Wanted == store.SessionDone || r.row(cw2.ID).Wanted == store.SessionDone {
		t.Fatal("MainMovedOn on lead must never stand down sibling coworkers")
	}
	if r.row(cwHelp.ID).Wanted == store.SessionDone {
		t.Fatal("MainMovedOn on lead must never stand down coworker's side helper")
	}

	// ExpireSide ends only cold side helpers, never coworkers themselves.
	r.svc.Cold = func(string) bool { return true }
	r.svc.ExpireSide()
	if r.row(cwHelp.ID).Wanted != store.SessionDone {
		t.Fatal("cold coworker side helper should expire")
	}
	if r.row(cw.ID).Wanted == store.SessionDone || r.row(cw2.ID).Wanted == store.SessionDone {
		t.Fatal("ExpireSide must never expire coworkers")
	}

	// Ending a coworker stands down its own side helpers.
	cwHelp2 := r.sideHelper(cw, "admin")
	if err := r.sess.SetWanted(cw.ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	cw.Wanted = store.SessionDone
	r.svc.SessionEnded(cw)
	if r.row(cwHelp2.ID).Wanted != store.SessionDone {
		t.Fatal("ending a coworker should stand down its side helpers")
	}
}
