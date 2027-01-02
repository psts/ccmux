package taskq

import (
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// Run is what a part's builder is started with: runner SDK, model and effort.
// Empty SDK means Claude (for backwards compatibility with parts filed before
// SDK selection).
type Run struct {
	SDK    string `json:"sdk,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// BuilderModels holds per-SDK default Normal and Hard model overrides from
// Settings -> Tasks.
type BuilderModels = store.BuilderModels

// NormalRun builds a Claude part unless its planner called it hard.
// HardRun is for the few that stay hard with the plan in hand.
// AgyNormalRun and AgyHardRun are the matching defaults for Antigravity.
var (
	NormalRun    = Run{Model: "opus", Effort: "medium"}
	HardRun      = Run{Model: "fable", Effort: "high"}
	AgyNormalRun = Run{SDK: store.SDKAntigravity, Model: "gemini-4-neon", Effort: "medium"}
	AgyHardRun   = Run{SDK: store.SDKAntigravity, Model: "gemini-4-neon", Effort: "high"}
)

// IsHard reports whether p was filed or edited as a hard part. Only the
// effort says so: a run saves the model it started on, and Settings -> Tasks
// may have a normal part run on the hard one's model.
func IsHard(p store.Part) bool {
	return p.Effort == HardRun.Effort
}

// WithRun returns p set to start as a hard part or a normal one, keeping p.SDK.
func WithRun(p store.Part, hard bool) store.Part {
	return WithRunSDK(p, hard, p.SDK)
}

// WithRunSDK returns p set to start as hard or normal on sdk ("" leaves the
// SDK to the Settings -> Tasks mode and the part's filer at start time).
func WithRunSDK(p store.Part, hard bool, sdk string) store.Part {
	sdk = strings.TrimSpace(sdk)
	run := defaultRun(sdk, hard)
	p.SDK, p.Model, p.Effort = sdk, run.Model, run.Effort
	return p
}

// RunOf is what part p starts with under the default mode (Same as the
// filer).
func RunOf(p store.Part) Run { return RunFor(p, "") }

// ResolveSDK is the SDK a part builds on: its own pick (explicit) wins, then
// an "Always" mode from Settings -> Tasks (claude, antigravity, opencode or
// codex), then the SDK of the session that filed it (filer), then Claude.
// Mode "" or store.BuilderFiler follows the filer.
func ResolveSDK(explicit, mode, filer string) string {
	if sdk := strings.TrimSpace(explicit); sdk != "" {
		return sdk
	}
	if m := strings.TrimSpace(mode); m != "" && m != store.BuilderFiler && store.ValidSDK(m) {
		return m
	}
	return store.NormalizeSDK(strings.TrimSpace(filer))
}

// RunFor resolves the SDK, model and effort part p starts with under mode,
// the Settings -> Tasks builder mode (ResolveSDK has the order), using
// built-in model defaults.
func RunFor(p store.Part, mode string) Run {
	return RunForWithDefaults(p, mode, nil)
}

// RunForWithDefaults resolves the SDK, model and effort part p starts with
// under mode and per-SDK default model overrides from Settings -> Tasks.
// A configured override for the resolved SDK takes precedence; otherwise a
// part's saved model and effort apply only on its own SDK, falling back to
// built-in defaults (empty model for OpenCode and Codex so the harness uses
// its own configured default).
func RunForWithDefaults(p store.Part, mode string, defaults map[string]BuilderModels) Run {
	sdk := ResolveSDK(p.SDK, mode, p.FilerSDK)
	hard := IsHard(p)
	rSDK := runSDK(sdk, p.SDK)
	if m := defaultModelOverride(defaults, sdk, hard); m != "" {
		return Run{SDK: rSDK, Model: m, Effort: effortFor(hard)}
	}
	if p.SDK == sdk && p.Model != "" && p.Effort != "" {
		return Run{SDK: sdk, Model: p.Model, Effort: p.Effort}
	}
	if sdk == store.SDKClaude && p.SDK == "" && p.Model != "" && p.Effort != "" {
		return Run{SDK: "", Model: p.Model, Effort: p.Effort}
	}
	return defaultRun(rSDK, hard)
}

func runSDK(resolved, partSDK string) string {
	if resolved == store.SDKClaude && strings.TrimSpace(partSDK) == "" {
		return ""
	}
	return resolved
}

func effortFor(hard bool) string {
	if hard {
		return HardRun.Effort
	}
	return NormalRun.Effort
}

func defaultModelOverride(defaults map[string]BuilderModels, sdk string, hard bool) string {
	if len(defaults) == 0 {
		return ""
	}
	dm, ok := defaults[sdk]
	if !ok {
		return ""
	}
	if hard {
		return strings.TrimSpace(dm.Hard)
	}
	return strings.TrimSpace(dm.Normal)
}

func defaultRun(sdk string, hard bool) Run {
	effort := effortFor(hard)
	switch store.NormalizeSDK(sdk) {
	case store.SDKAntigravity:
		if hard {
			return AgyHardRun
		}
		return AgyNormalRun
	case store.SDKOpenCode, store.SDKCodex:
		return Run{SDK: store.NormalizeSDK(sdk), Effort: effort}
	default:
		if hard {
			return Run{SDK: sdk, Model: HardRun.Model, Effort: effort}
		}
		return Run{SDK: sdk, Model: NormalRun.Model, Effort: effort}
	}
}
