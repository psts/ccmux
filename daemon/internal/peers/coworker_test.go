package peers

import (
	"strings"
	"testing"
)

func TestCoworkerBusRoutingWithMainAndSiblings(t *testing.T) {
	b := newMainBus(t)
	// Unregister the fixture's terminal peer named "app" so the plain repo name
	// resolves to app's main session (the normal Threads-only state).
	b.svc.Unregister(b.app)
	for _, pane := range []string{"cw1", "cw2", "cwhelp"} {
		b.hook.groups[pane] = "SHOP"
	}

	// Main session of app + two co-workers of app.
	mainApp := b.haveMain("maina", "app", false)
	b.setRunner("cw1", RunnerInfo{Name: "app-agy", Repo: "/r/app"})
	b.svc.EnsureRunnerPeer("cw1", "/r/app")
	cw1 := derivedID("cw1")

	b.setRunner("cw2", RunnerInfo{Name: "app-agy-2", Repo: "/r/app"})
	b.svc.EnsureRunnerPeer("cw2", "/r/app")
	cw2 := derivedID("cw2")

	// Cross-repo side helper routing for cw1 (distinct from main's backend-for-app).
	var routed []HelperRoute
	b.svc.ThreadRoute = func(senderPane, toName string) (HelperRoute, bool) {
		if senderPane == "cw1" && toName == "backend" {
			return HelperRoute{Repo: "/r/backend", Lead: "cw1-sess", Name: "backend-for-app-agy"}, true
		}
		return HelperRoute{}, false
	}
	b.svc.StartHelper = func(r HelperRoute) error {
		routed = append(routed, r)
		b.setRunner("cwhelp", RunnerInfo{Name: r.Name, Repo: r.Repo})
		b.svc.EnsureRunnerPeer("cwhelp", r.Repo)
		return nil
	}

	// 1. Co-worker messaging its own repo's plain name reaches the main session (never self error).
	if resp := b.svc.Send(SendReq{FromID: cw1, ToName: "app", Text: "syncing status"}); !resp.OK || resp.Error != "" {
		t.Fatalf("coworker -> own repo plain name: %+v", resp)
	}
	waitFor(t, func() bool { return len(b.to("maina")) == 1 })
	if got := b.to("maina")[0]; !strings.Contains(got, "app-agy|") || !strings.Contains(got, "syncing status") {
		t.Fatalf("main session received: %q", got)
	}

	// 2. Main session messaging a co-worker by its bus name reaches it directly.
	if resp := b.svc.Send(SendReq{FromID: mainApp, ToName: "app-agy", Text: "looks good"}); !resp.OK || resp.Error != "" {
		t.Fatalf("main -> coworker: %+v", resp)
	}
	waitFor(t, func() bool { return len(b.to("cw1")) == 1 })
	if got := b.to("cw1")[0]; !strings.Contains(got, "looks good") {
		t.Fatalf("coworker received: %q", got)
	}

	// 3. Co-worker messaging a sibling co-worker by bus name reaches it directly.
	if resp := b.svc.Send(SendReq{FromID: cw1, ToName: "app-agy-2", Text: "taking frontend"}); !resp.OK || resp.Error != "" {
		t.Fatalf("coworker -> sibling coworker: %+v", resp)
	}
	waitFor(t, func() bool { return len(b.to("cw2")) == 1 })
	if got := b.to("cw2")[0]; !strings.Contains(got, "taking frontend") {
		t.Fatalf("sibling received: %q", got)
	}

	// 4. Co-worker messaging another repo spawns its own side helper (backend-for-app-agy).
	if resp := b.svc.Send(SendReq{FromID: cw1, ToName: "backend", Text: "check schema"}); !resp.OK || !resp.Spawning {
		t.Fatalf("coworker -> other repo: %+v", resp)
	}
	waitFor(t, func() bool { return len(b.to("cwhelp")) == 1 })
	if len(routed) != 1 || routed[0].Name != "backend-for-app-agy" {
		t.Fatalf("helper route: %+v", routed)
	}
	if got := b.to("cwhelp")[0]; !strings.Contains(got, "check schema") {
		t.Fatalf("side helper received: %q", got)
	}
	_ = cw2
}
