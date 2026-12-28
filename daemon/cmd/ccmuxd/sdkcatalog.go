package main

import (
	"context"
	"encoding/json"
	"log"
	"os"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

type hostSDKCatalog struct {
	agents   *agent.Store
	agy      string
	opencode string
}

func (c hostSDKCatalog) Available(sdk string) bool {
	switch store.NormalizeSDK(sdk) {
	case store.SDKClaude:
		return true
	case store.SDKAntigravity:
		return c.agy != "" && agent.AgyLoggedIn(context.Background(), c.agy)
	case store.SDKOpenCode:
		return c.opencode != ""
	default:
		return false
	}
}

func (c hostSDKCatalog) List(ctx context.Context) []api.SDKInfo {
	loggedIn := c.agy != "" && agent.AgyLoggedIn(ctx, c.agy)
	agyInfo := api.SDKInfo{ID: store.SDKAntigravity, Name: "Antigravity", Available: loggedIn}
	if c.agy != "" {
		agyInfo.Version = agent.AgyVersion(ctx, c.agy)
		if loggedIn && c.agents != nil {
			if models, err := agent.AgyAvailableModels(ctx, c.agents.Root, c.agy); err == nil {
				agyInfo.Models = models
			} else {
				log.Printf("sdks: antigravity models unreadable: %v", err)
			}
		}
	}
	ocInfo := api.SDKInfo{ID: store.SDKOpenCode, Name: "OpenCode", Available: c.opencode != ""}
	if c.opencode != "" {
		ocInfo.Version = agent.OpenCodeVersion(ctx, c.opencode)
		if c.agents != nil {
			if models, err := agent.OpenCodeAvailableModels(ctx, c.agents.Root, c.opencode); err == nil {
				ocInfo.Models = models
			} else {
				log.Printf("sdks: opencode models unreadable: %v", err)
			}
		}
	}
	return []api.SDKInfo{
		{ID: store.SDKClaude, Name: "Claude", Available: true},
		agyInfo,
		ocInfo,
	}
}

func resolveOfflineStateFile(paths runner.Paths, sess store.RunnerSession, conv string) string {
	stateFile := paths.StateFile(conv)
	if _, err := os.Stat(stateFile); err != nil {
		if _, werr := os.Stat(paths.WalledStateFile(sess.ID)); werr == nil {
			return paths.WalledStateFile(sess.ID)
		}
	}
	return stateFile
}

// offlineMessagesForSDK reads a conversation from the store belonging to sdk.
func offlineMessagesForSDK(ctx context.Context, root, agy, opencode string, paths runner.Paths, sess store.RunnerSession, conv, sdk, mediaDir string) (json.RawMessage, error) {
	switch store.NormalizeSDK(sdk) {
	case store.SDKAntigravity:
		if agy == "" {
			return json.RawMessage("[]"), nil
		}
		stateFile := resolveOfflineStateFile(paths, sess, conv)
		return agent.AgyOfflineMessages(ctx, root, agy, sess.Cwd, conv, "--state", stateFile, "--media", mediaDir)
	case store.SDKOpenCode:
		if opencode == "" {
			return json.RawMessage("[]"), nil
		}
		stateFile := resolveOfflineStateFile(paths, sess, conv)
		return agent.OpenCodeOfflineMessages(ctx, root, opencode, sess.Cwd, conv, "--state", stateFile, "--media", mediaDir)
	default:
		return agent.ClaudeOfflineMessages(ctx, root, sess.Cwd, conv, "--media", mediaDir)
	}
}
