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

// NormalRun builds a Claude part unless its planner called it hard.
// HardRun is for the few that stay hard with the plan in hand.
// AgyNormalRun and AgyHardRun are the matching defaults for Antigravity.
var (
	NormalRun    = Run{Model: "opus", Effort: "medium"}
	HardRun      = Run{Model: "fable", Effort: "high"}
	AgyNormalRun = Run{SDK: store.SDKAntigravity, Model: "gemini-4-neon", Effort: "medium"}
	AgyHardRun   = Run{SDK: store.SDKAntigravity, Model: "gemini-4-neon", Effort: "high"}
)

// IsHard reports whether p was filed or edited as a hard part.
func IsHard(p store.Part) bool {
	return p.Model != "" && p.Effort != "" && (p.Model == HardRun.Model || p.Effort == HardRun.Effort)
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
// an "Always" mode from Settings -> Tasks (claude or antigravity), then the
// SDK of the session that filed it (filer), then Claude. Mode "" or
// store.BuilderFiler follows the filer.
func ResolveSDK(explicit, mode, filer string) string {
	if sdk := strings.TrimSpace(explicit); sdk != "" {
		return sdk
	}
	if m := strings.TrimSpace(mode); m == store.SDKClaude || m == store.SDKAntigravity {
		return m
	}
	return store.NormalizeSDK(strings.TrimSpace(filer))
}

// RunFor resolves the SDK, model and effort part p starts with under mode,
// the Settings -> Tasks builder mode (ResolveSDK has the order). A part's
// saved model and effort apply only on its own SDK: one that resolves to
// another SDK maps normal/hard to that SDK's models.
func RunFor(p store.Part, mode string) Run {
	if ResolveSDK(p.SDK, mode, p.FilerSDK) == store.SDKAntigravity {
		if p.SDK == store.SDKAntigravity && p.Model != "" && p.Effort != "" {
			return Run{SDK: store.SDKAntigravity, Model: p.Model, Effort: p.Effort}
		}
		return defaultRun(store.SDKAntigravity, IsHard(p))
	}
	if p.Model != "" && p.Effort != "" && p.SDK != store.SDKAntigravity {
		return Run{SDK: p.SDK, Model: p.Model, Effort: p.Effort}
	}
	run := defaultRun(store.SDKClaude, IsHard(p))
	run.SDK = p.SDK
	return run
}

func defaultRun(sdk string, hard bool) Run {
	if sdk == store.SDKAntigravity {
		if hard {
			return AgyHardRun
		}
		return AgyNormalRun
	}
	if hard {
		return HardRun
	}
	return NormalRun
}
