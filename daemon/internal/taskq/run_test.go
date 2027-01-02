package taskq

import (
	"reflect"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
)

// A part is filed normal unless its planner calls it hard, and a part from
// before parts had a model starts as a normal one.
func TestRun_NormalUnlessHard(t *testing.T) {
	normal, hard := WithRun(store.Part{Plan: "p"}, false), WithRun(store.Part{Plan: "p"}, true)
	if RunOf(normal) != NormalRun || RunOf(hard) != HardRun || NormalRun == HardRun {
		t.Fatalf("normal = %+v, hard = %+v", RunOf(normal), RunOf(hard))
	}
	if normal.Plan != "p" || hard.Model != HardRun.Model || hard.Effort != HardRun.Effort {
		t.Fatalf("WithRun changed more than the run: %+v %+v", normal, hard)
	}
	if got := RunOf(store.Part{}); got != NormalRun {
		t.Fatalf("a part filed with no model starts with %+v, want the normal run", got)
	}
	if got := RunOf(store.Part{Model: "fable"}); got != NormalRun {
		t.Fatalf("half a run = %+v, want the normal run", got)
	}
}

// What a part is built with changes like its plan: only before the task starts.
func TestRun_EditOnlyBeforeItStarts(t *testing.T) {
	p := WithRun(store.Part{ID: 1}, false)
	next, err := EditRun(store.Task{ID: 1, Status: Waiting}, p, true)
	if err != nil || RunOf(next) != HardRun {
		t.Fatalf("a waiting task's part = %+v, %v", next, err)
	}
	back, err := EditRun(store.Task{ID: 1, Status: Waiting}, next, false)
	if err != nil || RunOf(back) != NormalRun {
		t.Fatalf("back to normal = %+v, %v", back, err)
	}
	for _, status := range []string{Running, NeedsYou, ReadyToMerge, Done} {
		got, err := EditRun(store.Task{ID: 1, Status: status}, p, true)
		if err == nil || !reflect.DeepEqual(got, p) {
			t.Errorf("a %s task's part was changed: %+v, %v", status, got, err)
		}
	}
}

func TestRunFor_ResolvesDefaultAndExplicitSDK(t *testing.T) {
	normal := WithRun(store.Part{Plan: "p"}, false)
	hard := WithRun(store.Part{Plan: "p"}, true)
	if got := RunFor(normal, store.SDKAntigravity); got != AgyNormalRun {
		t.Fatalf("normal waiting part under antigravity default = %+v, want %+v", got, AgyNormalRun)
	}
	if got := RunFor(hard, store.SDKAntigravity); got != AgyHardRun {
		t.Fatalf("hard waiting part under antigravity default = %+v, want %+v", got, AgyHardRun)
	}
	pinnedClaude := WithRunSDK(store.Part{Plan: "p"}, false, store.SDKClaude)
	if got := RunFor(pinnedClaude, store.SDKAntigravity); got.SDK != store.SDKClaude || got.Model != NormalRun.Model {
		t.Fatalf("explicit claude part under antigravity default = %+v", got)
	}
	pinnedAgy := WithRunSDK(store.Part{Plan: "p"}, true, store.SDKAntigravity)
	if got := RunFor(pinnedAgy, store.SDKClaude); got != AgyHardRun {
		t.Fatalf("explicit antigravity hard part under claude default = %+v", got)
	}
	toggled, err := EditRun(store.Task{ID: 1, Status: Waiting}, pinnedAgy, false)
	if err != nil || RunFor(toggled, store.SDKClaude) != AgyNormalRun {
		t.Fatalf("EditRun on antigravity part lost its SDK: %+v %v", toggled, err)
	}
	failed := WithRun(store.Part{ID: 2, Status: Failed}, true)
	switched, err := EditSDK(store.Task{ID: 1, Status: NeedsYou}, failed, store.SDKAntigravity)
	if err != nil || RunOf(switched) != AgyHardRun {
		t.Fatalf("EditSDK on failed part = %+v %v, want AgyHardRun", switched, err)
	}
	cleared, err := EditSDK(store.Task{ID: 1, Status: Waiting}, pinnedAgy, "")
	if err != nil || cleared.SDK != "" || RunOf(cleared) != HardRun {
		t.Fatalf("EditSDK clearing antigravity hard part = %+v %v, want HardRun", cleared, err)
	}
	backClaude, err := EditSDK(store.Task{ID: 1, Status: Waiting}, WithRunSDK(store.Part{ID: 3}, false, store.SDKAntigravity), store.SDKClaude)
	if err != nil || backClaude.SDK != store.SDKClaude || backClaude.Model != NormalRun.Model || backClaude.Effort != NormalRun.Effort {
		t.Fatalf("EditSDK switching antigravity normal to claude = %+v %v", backClaude, err)
	}
	if _, err := EditSDK(store.Task{ID: 1, Status: Running}, store.Part{ID: 2, Status: Running}, store.SDKAntigravity); err == nil {
		t.Fatal("EditSDK allowed changing a running part")
	}
	if _, err := EditSDK(store.Task{ID: 1, Status: Waiting}, normal, "bogus"); err == nil {
		t.Fatal("EditSDK accepted unknown sdk")
	}
}

// ResolveSDK: a part's own pick wins, then an "Always" setting, then the
// SDK of the session that filed it, then Claude.
func TestResolveSDK_Precedence(t *testing.T) {
	const c, a = store.SDKClaude, store.SDKAntigravity
	cases := []struct{ explicit, mode, filer, want string }{
		{"", "", "", c},
		{"", "", c, c},
		{"", "", a, a},
		{"", store.BuilderFiler, "", c},
		{"", store.BuilderFiler, c, c},
		{"", store.BuilderFiler, a, a},
		{"", c, "", c},
		{"", c, c, c},
		{"", c, a, c},
		{"", a, "", a},
		{"", a, c, a},
		{"", a, a, a},
		{c, "", a, c},
		{c, store.BuilderFiler, a, c},
		{c, a, a, c},
		{a, "", c, a},
		{a, store.BuilderFiler, c, a},
		{a, c, c, a},
		{" antigravity ", c, c, a},
	}
	for _, k := range cases {
		if got := ResolveSDK(k.explicit, k.mode, k.filer); got != k.want {
			t.Errorf("ResolveSDK(%q, %q, %q) = %q, want %q", k.explicit, k.mode, k.filer, got, k.want)
		}
	}
}

// A normal part that ran on the hard one's model is still a normal part: a
// retry keeps its effort and follows Settings -> Tasks as one.
func TestIsHard_ReadsTheEffortNotTheModel(t *testing.T) {
	ran := store.Part{Plan: "p", Model: HardRun.Model, Effort: NormalRun.Effort}
	if IsHard(ran) {
		t.Fatal("a normal part on the hard model reads as hard")
	}
	defaults := map[string]BuilderModels{store.SDKClaude: {Normal: "fable", Hard: "opus-max"}}
	if got := RunForWithDefaults(ran, store.SDKClaude, defaults); got.Model != "fable" || got.Effort != "medium" {
		t.Fatalf("retry = %+v, want the normal model at medium effort", got)
	}
	if !IsHard(WithRun(store.Part{Plan: "p"}, true)) || IsHard(store.Part{}) {
		t.Fatal("a part filed hard must read hard, and one never set must not")
	}
}

// RunFor follows the filer under "Same as the filer" and keeps the model
// rules: a part's saved model only applies to its own SDK.
func TestRunFor_FollowsFiler(t *testing.T) {
	normal := WithRun(store.Part{Plan: "p", FilerSDK: store.SDKAntigravity}, false)
	hard := WithRun(store.Part{Plan: "p", FilerSDK: store.SDKAntigravity}, true)
	if got := RunFor(normal, store.BuilderFiler); got != AgyNormalRun {
		t.Fatalf("antigravity-filed normal part = %+v, want %+v", got, AgyNormalRun)
	}
	if got := RunFor(hard, ""); got != AgyHardRun {
		t.Fatalf("antigravity-filed hard part = %+v, want %+v", got, AgyHardRun)
	}
	if got := RunFor(hard, store.SDKClaude); got != HardRun {
		t.Fatalf("antigravity-filed hard part under Always Claude = %+v, want %+v", got, HardRun)
	}
	claudeFiled := WithRun(store.Part{Plan: "p", FilerSDK: store.SDKClaude}, false)
	if got := RunFor(claudeFiled, store.BuilderFiler); got != NormalRun {
		t.Fatalf("claude-filed part = %+v, want %+v", got, NormalRun)
	}
	if got := RunFor(claudeFiled, store.SDKAntigravity); got != AgyNormalRun {
		t.Fatalf("claude-filed part under Always Antigravity = %+v, want %+v", got, AgyNormalRun)
	}
}

func TestRunForWithDefaults_AllSDKsAndOverrides(t *testing.T) {
	ocFiled := WithRun(store.Part{Plan: "p", FilerSDK: store.SDKOpenCode}, false)
	if got := RunForWithDefaults(ocFiled, store.BuilderFiler, nil); got != (Run{SDK: store.SDKOpenCode, Effort: "medium"}) {
		t.Fatalf("opencode-filed normal = %+v, want empty model + medium effort", got)
	}
	codexHard := WithRunSDK(store.Part{Plan: "p"}, true, store.SDKCodex)
	if !IsHard(codexHard) {
		t.Fatalf("IsHard(codexHard) = false, want true (part=%+v)", codexHard)
	}
	if got := RunForWithDefaults(codexHard, store.BuilderFiler, nil); got != (Run{SDK: store.SDKCodex, Effort: "high"}) {
		t.Fatalf("codex hard without override = %+v, want empty model + high effort", got)
	}
	defaults := map[string]BuilderModels{
		store.SDKClaude:      {Normal: "sonnet", Hard: "opus-max"},
		store.SDKAntigravity: {Normal: "gemini-4-pro", Hard: "gemini-4-ultra"},
		store.SDKOpenCode:    {Normal: "openai/gpt-5", Hard: "openai/o3"},
		store.SDKCodex:       {Normal: "gpt-5-codex", Hard: "o3-codex"},
	}
	if got := RunForWithDefaults(WithRun(store.Part{Plan: "p"}, false), store.BuilderFiler, defaults); got != (Run{Model: "sonnet", Effort: "medium"}) {
		t.Fatalf("claude normal override = %+v", got)
	}
	if got := RunForWithDefaults(WithRun(store.Part{Plan: "p"}, true), store.SDKClaude, defaults); got != (Run{Model: "opus-max", Effort: "high"}) {
		t.Fatalf("claude hard override = %+v", got)
	}
	if got := RunForWithDefaults(WithRunSDK(store.Part{Plan: "p"}, true, store.SDKAntigravity), store.SDKClaude, defaults); got != (Run{SDK: store.SDKAntigravity, Model: "gemini-4-ultra", Effort: "high"}) {
		t.Fatalf("antigravity hard override = %+v", got)
	}
	if got := RunForWithDefaults(ocFiled, store.BuilderFiler, defaults); got != (Run{SDK: store.SDKOpenCode, Model: "openai/gpt-5", Effort: "medium"}) {
		t.Fatalf("opencode normal override = %+v", got)
	}
	if got := RunForWithDefaults(codexHard, store.BuilderFiler, defaults); got != (Run{SDK: store.SDKCodex, Model: "o3-codex", Effort: "high"}) {
		t.Fatalf("codex hard override = %+v", got)
	}
	// Always OpenCode / Always Codex override filer.
	if got := RunForWithDefaults(WithRun(store.Part{Plan: "p", FilerSDK: store.SDKClaude}, true), store.SDKOpenCode, defaults); got != (Run{SDK: store.SDKOpenCode, Model: "openai/o3", Effort: "high"}) {
		t.Fatalf("always opencode hard = %+v", got)
	}
	// EditSDK accepts opencode and codex and preserves hard flag.
	switched, err := EditSDK(store.Task{ID: 1, Status: Waiting}, codexHard, store.SDKOpenCode)
	if err != nil || switched.SDK != store.SDKOpenCode || !IsHard(switched) {
		t.Fatalf("EditSDK codex->opencode = %+v %v", switched, err)
	}
}
