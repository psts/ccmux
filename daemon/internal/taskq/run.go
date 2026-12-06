package taskq

import (
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// Run is what a part's builder is started with: runner SDK, model and effort.
// Empty SDK means Claude (for backwards compatibility with parts filed before
// SDK selection).
type Run struct{ SDK, Model, Effort string }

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
// SDK to the queue's Builder SDK setting at start time).
func WithRunSDK(p store.Part, hard bool, sdk string) store.Part {
	sdk = strings.TrimSpace(sdk)
	run := defaultRun(sdk, hard)
	p.SDK, p.Model, p.Effort = sdk, run.Model, run.Effort
	return p
}

// RunOf is what part p starts with under the default (Claude) builder SDK.
func RunOf(p store.Part) Run { return RunFor(p, "") }

// RunFor resolves the SDK, model and effort part p starts with given the
// queue's default builder SDK (from Settings -> Tasks). An explicit p.SDK wins
// over defaultSDK; an empty p.SDK adopts defaultSDK and maps normal/hard to
// that SDK's models so already-waiting tasks follow a settings switch cleanly.
func RunFor(p store.Part, defaultSDK string) Run {
	eff := p.SDK
	if eff == "" {
		eff = strings.TrimSpace(defaultSDK)
	}
	if eff == store.SDKAntigravity {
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
