package main

import (
	"context"
	"encoding/json"
	"os"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

type hostSDKCatalog struct {
	agents *agent.Store
	agy    string
}

func (c hostSDKCatalog) Available(sdk string) bool {
	if store.NormalizeSDK(sdk) == store.SDKClaude {
		return true
	}
	return sdk == store.SDKAntigravity && c.agy != "" && agent.AgyLoggedIn(context.Background(), c.agy)
}

func (c hostSDKCatalog) List(ctx context.Context) []api.SDKInfo {
	loggedIn := c.agy != "" && agent.AgyLoggedIn(ctx, c.agy)
	agyInfo := api.SDKInfo{ID: store.SDKAntigravity, Name: "Antigravity", Available: loggedIn}
	if c.agy != "" {
		agyInfo.Version = agent.AgyVersion(ctx, c.agy)
		if loggedIn && c.agents != nil {
			if models, err := agent.AgyAvailableModels(ctx, c.agents.Root, c.agy); err == nil {
				agyInfo.Models = models
			}
		}
	}
	return []api.SDKInfo{
		{ID: store.SDKClaude, Name: "Claude", Available: true},
		agyInfo,
	}
}

// offlineMessagesForSDK reads a conversation from the store belonging to sdk.
func offlineMessagesForSDK(ctx context.Context, root, agy string, paths runner.Paths, sess store.RunnerSession, conv, sdk, mediaDir string) (json.RawMessage, error) {
	if store.NormalizeSDK(sdk) != store.SDKAntigravity {
		return agent.ClaudeOfflineMessages(ctx, root, sess.Cwd, conv, "--media", mediaDir)
	}
	if agy == "" {
		return json.RawMessage("[]"), nil
	}
	stateFile := paths.StateFile(conv)
	if _, err := os.Stat(stateFile); err != nil {
		if _, werr := os.Stat(paths.WalledStateFile(sess.ID)); werr == nil {
			stateFile = paths.WalledStateFile(sess.ID)
		}
	}
	return agent.AgyOfflineMessages(ctx, root, agy, sess.Cwd, conv, "--state", stateFile, "--media", mediaDir)
}
