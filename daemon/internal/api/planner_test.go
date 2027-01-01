package api

import (
	"errors"
	"net/http"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
)

func TestPlannerSDK_FollowsAnyMainSessionSDK(t *testing.T) {
	cases := []struct {
		name string
		sdk  string
	}{
		{"claude", store.SDKClaude},
		{"antigravity", store.SDKAntigravity},
		{"opencode", store.SDKOpenCode},
		{"codex", store.SDKCodex},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, st, repo := plannerServer(t)
			s.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
			lead := store.RunnerSession{
				ID: "lead-" + tc.name, PaneID: "pane-lead-" + tc.name, Cwd: repo,
				SDK: tc.sdk, Wanted: store.SessionRunning, WorkspaceID: "ws-app", Kind: store.SessionLead,
			}
			if err := st.AddRunnerSession(lead); err != nil {
				t.Fatal(err)
			}
			id := addItem(t, s, repo, "Follow "+tc.name+" lead")
			makeTask(t, s, id, `{"workspaceId":"ws-app"}`, http.StatusOK)
			got := planners(t, st)
			if len(got) != 1 || got[0].SDKName() != tc.sdk {
				t.Fatalf("planner for %s lead = %+v, want sdk %s", tc.sdk, got, tc.sdk)
			}
		})
	}
}

func TestPlannerSDK_FallsBackToDefaultSessionSDKWhenNoLead(t *testing.T) {
	for _, wantSDK := range []string{store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex} {
		t.Run(wantSDK, func(t *testing.T) {
			s, _, st, repo := plannerServer(t)
			s.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
			if err := s.mgr.SetDefaultSessionSDK(wantSDK); err != nil {
				t.Fatal(err)
			}
			id := addItem(t, s, repo, "No lead yet")
			makeTask(t, s, id, `{"workspaceId":"ws-app"}`, http.StatusOK)
			got := planners(t, st)
			if len(got) != 1 || got[0].SDKName() != wantSDK {
				t.Fatalf("planner with defaultSessionSdk=%s = %+v, want %s", wantSDK, got, wantSDK)
			}
		})
	}
}

func TestPlannerSDK_LeadUnavailableFallsBackToDefaultOrFailsClearly(t *testing.T) {
	// Lead is on codex (unavailable), defaultSessionSdk is opencode (available) -> uses opencode.
	s, _, st, repo := plannerServer(t)
	s.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: true, codex: false})
	if err := s.mgr.SetDefaultSessionSDK(store.SDKOpenCode); err != nil {
		t.Fatal(err)
	}
	lead := store.RunnerSession{
		ID: "lead-codex", PaneID: "pane-lead-codex", Cwd: repo,
		SDK: store.SDKCodex, Wanted: store.SessionRunning, WorkspaceID: "ws-app", Kind: store.SessionLead,
	}
	if err := st.AddRunnerSession(lead); err != nil {
		t.Fatal(err)
	}
	id := addItem(t, s, repo, "Fallback to available default")
	makeTask(t, s, id, `{"workspaceId":"ws-app"}`, http.StatusOK)
	got := planners(t, st)
	if len(got) != 1 || got[0].SDKName() != store.SDKOpenCode {
		t.Fatalf("fallback planner = %+v, want opencode", got)
	}

	// Both lead (codex) and defaultSessionSdk (opencode) unavailable -> fails with 409, no silent Claude fallback.
	s2, _, st2, repo2 := plannerServer(t)
	s2.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: false, codex: false})
	if err := s2.mgr.SetDefaultSessionSDK(store.SDKOpenCode); err != nil {
		t.Fatal(err)
	}
	lead2 := store.RunnerSession{
		ID: "lead-codex-2", PaneID: "pane-lead-codex-2", Cwd: repo2,
		SDK: store.SDKCodex, Wanted: store.SessionRunning, WorkspaceID: "ws-app", Kind: store.SessionLead,
	}
	if err := st2.AddRunnerSession(lead2); err != nil {
		t.Fatal(err)
	}
	id2 := addItem(t, s2, repo2, "Fail clearly when default also unavailable")
	makeTask(t, s2, id2, `{"workspaceId":"ws-app"}`, http.StatusConflict)
	if left := planners(t, st2); len(left) != 0 {
		t.Fatalf("unavailable default started planner %+v, want none", left)
	}
}

func TestPlannerSDK_DirectValidationAndErrorStatuses(t *testing.T) {
	s, _, _, _ := plannerServer(t)
	s.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: true, codex: false})

	if _, err := s.plannerSDK("ws-app", "bogus", ""); !errors.Is(err, errInvalidSDK) || plannerSDKStatus(err) != http.StatusBadRequest {
		t.Fatalf("plannerSDK(bogus) = %v (status %d), want 400 errInvalidSDK", err, plannerSDKStatus(err))
	}
	if _, err := s.plannerSDK("ws-app", store.SDKCodex, ""); !errors.Is(err, errCodexUnavailable) || plannerSDKStatus(err) != http.StatusConflict {
		t.Fatalf("plannerSDK(codex unavailable) = %v (status %d), want 409 errCodexUnavailable", err, plannerSDKStatus(err))
	}
	if got, err := s.plannerSDK("ws-app", store.SDKOpenCode, ""); err != nil || got != store.SDKOpenCode {
		t.Fatalf("plannerSDK(opencode) = %q, %v; want opencode, nil", got, err)
	}
	if status := plannerSDKStatus(errors.New("db read failed")); status != http.StatusInternalServerError {
		t.Fatalf("plannerSDKStatus(db error) = %d, want 500", status)
	}
}

func TestPlannerPass_PreservesNonClaudeSDKAndFallsBackToDefault(t *testing.T) {
	s, sup, st, repo := plannerServer(t)
	s.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
	id := addItem(t, s, repo, "Plan on OpenCode")
	makeTask(t, s, id, `{"workspaceId":"ws-app","sdk":"opencode","model":"opencode/deepseek-v4.1-flash-free"}`, http.StatusOK)
	first := planners(t, st)
	if len(first) != 1 || first[0].SDKName() != store.SDKOpenCode || first[0].Model != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("initial opencode planner = %+v", first)
	}

	// Ending the planner lets PlannerPass recreate it on OpenCode with the same model.
	if err := sup.SetWanted(first[0].ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	s.PlannerPass()
	recreated := planners(t, st)
	if len(recreated) != 1 || recreated[0].ID == first[0].ID || recreated[0].SDKName() != store.SDKOpenCode || recreated[0].Model != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("recreated opencode planner = %+v", recreated)
	}

	// If OpenCode becomes unavailable and defaultSessionSdk is codex (available), PlannerPass falls back to codex.
	if err := s.mgr.SetDefaultSessionSDK(store.SDKCodex); err != nil {
		t.Fatal(err)
	}
	if err := sup.SetWanted(recreated[0].ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	s.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: false, codex: true})
	s.PlannerPass()
	fallback := planners(t, st)
	if len(fallback) != 1 || fallback[0].SDKName() != store.SDKCodex || fallback[0].Model != "" {
		t.Fatalf("fallback codex planner = %+v", fallback)
	}

	// If both previous SDK (codex) and defaultSessionSdk (codex) are unavailable, PlannerPass does not silently start Claude.
	if err := sup.SetWanted(fallback[0].ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	s.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: false, codex: false})
	s.PlannerPass()
	if left := planners(t, st); len(left) != 0 {
		t.Fatalf("unavailable default in PlannerPass started planner %+v, want none", left)
	}
}

type errLeadRows struct {
	runnerRows
	err error
}

func (e errLeadRows) RunnerLead(string) (*store.RunnerSession, error) {
	return nil, e.err
}

func TestPlannerSDK_DBReadErrorsNeverGuessClaude(t *testing.T) {
	// Corrupt default_session_sdk in the store: Make task returns 500 and creates no planner.
	s, _, st, repo := plannerServer(t)
	if err := st.SetSetting("default_session_sdk", "corrupted"); err != nil {
		t.Fatal(err)
	}
	id := addItem(t, s, repo, "Corrupt default sdk")
	makeTask(t, s, id, `{"workspaceId":"ws-app"}`, http.StatusInternalServerError)
	if left := planners(t, st); len(left) != 0 {
		t.Fatalf("corrupt default_session_sdk started planner %+v, want none", left)
	}

	// RunnerLead DB error: plannerSDK returns an error (500) instead of silently defaulting to Claude.
	s2, _, st2, _ := plannerServer(t)
	s2.runnerRows = errLeadRows{runnerRows: st2, err: errors.New("sqlite busy")}
	if sdk, err := s2.plannerSDK("ws-app", "", ""); err == nil || sdk != "" || plannerSDKStatus(err) != http.StatusInternalServerError {
		t.Fatalf("plannerSDK with RunnerLead error = %q, %v (status %d); want 500 error", sdk, err, plannerSDKStatus(err))
	}
}
