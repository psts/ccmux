package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// Which login a Claude session starts on. Its model calls go through the LLM
// proxy, which puts an account's own key on them, so a session is started on a
// stand-in (llmproxy.ProxyOAuthPlaceholder) that survives the host's login
// running out. But Claude Code asks Anthropic for some things past the proxy,
// Artifacts among them, and there the stand-in is refused (to-do #771).
//
//   - A person's open session starts on the host's own login while that works.
//   - A person's walled session keeps the stand-in, and srtwrap, outside the
//     walls, swaps it on the Artifact addresses alone (srtwrap/claude.mjs).
//   - A builder, a helper and a role agent keep the stand-in: they are given
//     no Artifacts, and must not stop when the login runs out.

const claudeTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN"

func claudeLoginFile(home string) string {
	return filepath.Join(home, ".claude", ".credentials.json")
}

// claudeLoginUsable reports whether the host's Claude login works now, or can
// be renewed by the session that starts on it. No file is a host that is
// signed out; one that cannot be read is an error, never "signed out".
func claudeLoginUsable(file string, now time.Time) (bool, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var f struct {
		Login struct {
			AccessToken  string `json:"accessToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			RefreshToken string `json:"refreshToken"`
			RefreshEnds  int64  `json:"refreshTokenExpiresAt"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(b, &f) != nil {
		return false, fmt.Errorf("%s is not the JSON it should be", file) // its own words may quote the file
	}
	at, l := now.UnixMilli(), f.Login
	if l.RefreshToken != "" && (l.RefreshEnds == 0 || l.RefreshEnds > at) {
		return true, nil
	}
	return l.AccessToken != "" && l.ExpiresAt > at, nil
}

// ownLogin takes the stand-in from the sessions that start on the host's login.
type ownLogin struct {
	// open reports a session that runs outside any walls.
	open func(store.RunnerSession) (bool, error)
	// usable reports a host login that works.
	usable func() (bool, error)
	// thirdParty reports an account that is not Anthropic's: the person's
	// login has no business on a route to one.
	thirdParty func(account string) (bool, error)
}

type sessionEnvFunc = func(store.RunnerSession) map[string]string

func (o ownLogin) wrap(next sessionEnvFunc) sessionEnvFunc {
	return func(sess store.RunnerSession) map[string]string {
		env := next(sess)
		if env[claudeTokenEnv] == llmproxy.ProxyOAuthPlaceholder && o.applies(sess) {
			delete(env, claudeTokenEnv)
		}
		return env
	}
}

// applies is false whenever something cannot be read: the stand-in only costs
// Artifacts, a login that is not there costs the session.
func (o ownLogin) applies(sess store.RunnerSession) bool {
	if sess.Role != "" || sess.Kind == store.SessionAgent {
		return false
	}
	other, err := o.thirdParty(sess.LLMAccount)
	if err != nil {
		log.Printf("session %s keeps the stand-in login: its account was not read: %v", sess.ID, err)
		return false
	}
	open, err := o.open(sess)
	if err != nil {
		log.Printf("session %s keeps the stand-in login: its sandbox mode was not read: %v", sess.ID, err)
		return false
	}
	if other || !open {
		return false
	}
	usable, err := o.usable()
	if err != nil {
		log.Printf("session %s keeps the stand-in login, so it has no Artifacts: the host's login was not read: %v", sess.ID, err)
	}
	return err == nil && usable
}

// runsOpen reports a session that starts outside any walls.
func (s *sandbox) runsOpen(sess store.RunnerSession) (bool, error) {
	res, err := s.resolveSessionPolicy(sess)
	return err == nil && res.mode == walls.RepoModeOff, err
}

// srtClaudeLogin is the login file srtwrap reads for a walled session, ""
// for one that gets none.
func (s *sandbox) srtClaudeLogin(sess store.RunnerSession, res resolvedSessionSandbox) string {
	if res.mode != walls.RepoModeStandard || sess.Role != "" || sess.SDKName() != store.SDKClaude || s.home == "" {
		return ""
	}
	return claudeLoginFile(s.home)
}
