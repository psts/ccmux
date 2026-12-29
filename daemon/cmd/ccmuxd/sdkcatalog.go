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
	codexAcp string
}

func (c hostSDKCatalog) Available(sdk string) bool {
	switch store.NormalizeSDK(sdk) {
	case store.SDKClaude:
		return true
	case store.SDKAntigravity:
		return c.agy != "" && agent.AgyLoggedIn(context.Background(), c.agy)
	case store.SDKOpenCode:
		return c.opencode != ""
	case store.SDKCodex:
		return c.codexAcp != ""
	default:
		return false
	}
}

func (c hostSDKCatalog) agySDKInfo(ctx context.Context) api.SDKInfo {
	loggedIn := c.agy != "" && agent.AgyLoggedIn(ctx, c.agy)
	info := api.SDKInfo{ID: store.SDKAntigravity, Name: "Antigravity", Available: loggedIn}
	if c.agy == "" {
		return info
	}
	info.Version = agent.AgyVersion(ctx, c.agy)
	if loggedIn && c.agents != nil {
		if models, err := agent.AgyAvailableModels(ctx, c.agents.Root, c.agy); err == nil {
			info.Models = models
		} else {
			log.Printf("sdks: antigravity models unreadable: %v", err)
		}
	}
	return info
}

func (c hostSDKCatalog) openCodeSDKInfo(ctx context.Context) api.SDKInfo {
	info := api.SDKInfo{ID: store.SDKOpenCode, Name: "OpenCode", Available: c.opencode != ""}
	if c.opencode == "" {
		return info
	}
	info.Version = agent.OpenCodeVersion(ctx, c.opencode)
	if c.agents != nil {
		if models, err := agent.OpenCodeAvailableModels(ctx, c.agents.Root, c.opencode); err == nil {
			info.Models = models
		} else {
			log.Printf("sdks: opencode models unreadable: %v", err)
		}
	}
	return info
}

func (c hostSDKCatalog) codexSDKInfo(ctx context.Context) api.SDKInfo {
	info := api.SDKInfo{ID: store.SDKCodex, Name: "Codex", Available: c.codexAcp != ""}
	if c.codexAcp == "" {
		return info
	}
	info.Version = agent.CodexVersion(ctx, c.codexAcp)
	if c.agents != nil {
		if models, err := agent.CodexAvailableModels(ctx, c.agents.Root, c.codexAcp); err == nil {
			info.Models = models
		} else {
			log.Printf("sdks: codex models unreadable: %v", err)
		}
	}
	return info
}

func (c hostSDKCatalog) List(ctx context.Context) []api.SDKInfo {
	return []api.SDKInfo{
		{ID: store.SDKClaude, Name: "Claude", Available: true},
		c.agySDKInfo(ctx),
		c.openCodeSDKInfo(ctx),
		c.codexSDKInfo(ctx),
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
func offlineMessagesForSDK(ctx context.Context, root, agy, opencode, codexAcp string, paths runner.Paths, sess store.RunnerSession, conv, sdk, mediaDir string) (json.RawMessage, error) {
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
	case store.SDKCodex:
		if codexAcp == "" {
			return json.RawMessage("[]"), nil
		}
		stateFile := resolveOfflineStateFile(paths, sess, conv)
		return agent.CodexOfflineMessages(ctx, root, codexAcp, sess.Cwd, conv, "--state", stateFile, "--media", mediaDir)
	default:
		return agent.ClaudeOfflineMessages(ctx, root, sess.Cwd, conv, "--media", mediaDir)
	}
}
