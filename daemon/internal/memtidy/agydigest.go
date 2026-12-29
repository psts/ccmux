package memtidy

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"ccmux.dev/ccmuxd/internal/store"
)

// agyCache is the JSON shape written by agyserve's ACPTranscript.serialize
// (<state>.transcript.json).
type agyCache struct {
	Version int       `json:"version"`
	Turns   []agyTurn `json:"turns"`
}

type agyTurn struct {
	Info struct {
		Role string `json:"role"`
	} `json:"info"`
	Parts []agyPart `json:"parts"`
}

type agyPart struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Tool  string `json:"tool"`
	State struct {
		Input json.RawMessage `json:"input"`
	} `json:"state"`
}

// isAcpSDK reports whether sdk runs through agyserve and writes a
// .transcript.json cache (Antigravity, OpenCode, or Codex).
func isAcpSDK(sdk string) bool {
	switch store.NormalizeSDK(sdk) {
	case store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex:
		return true
	default:
		return false
	}
}

// agyTranscriptPaths returns the candidate transcript cache paths for one
// session row (its active conversation, its walled state file, and any
// ACP conversations — Antigravity, OpenCode, Codex — it left behind on clean
// start or SDK switch).
func agyTranscriptPaths(sessionsDir string, r store.RunnerSession) []string {
	if sessionsDir == "" {
		return nil
	}
	var out []string
	if isAcpSDK(r.SDKName()) {
		if conv := r.ConversationID(); conv != "" {
			out = append(out, filepath.Join(sessionsDir, conv+".state.json.transcript.json"))
		}
		if r.ID != "" {
			out = append(out, filepath.Join(sessionsDir, r.ID+".own", "state.json.transcript.json"))
		}
	}
	for _, left := range r.Left {
		if left.ID != "" && isAcpSDK(left.SDK) {
			out = append(out, filepath.Join(sessionsDir, left.ID+".state.json.transcript.json"))
		}
	}
	return out
}

// digestAgy turns an Antigravity cached transcript (.transcript.json) into the
// same plain-text digest format as Claude's JSONL transcripts: person and
// Antigravity text plus one short line per tool call, leaving out reasoning
// and tool results.
func digestAgy(path string) (string, error) {
	raw, err := readCache(path)
	if err != nil {
		return "", err
	}
	var doc agyCache
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", fmt.Errorf("not a valid Antigravity transcript cache: %w", err)
	}
	if doc.Version < 1 {
		return "", fmt.Errorf("unsupported Antigravity transcript cache version %d", doc.Version)
	}
	var b strings.Builder
	for _, t := range doc.Turns {
		writeAgyTurn(&b, t)
	}
	return headTail(b.String(), convHead, convTail), nil
}

// maxCache is the largest transcript cache that is read: the file is read
// whole, in the daemon.
const maxCache = 64 << 20

// readCache reads a cache file. A walled session can write its own, so it
// is not followed if it is a link, and not read if it is too big or no
// plain file.
func readCache(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxCache {
		return nil, fmt.Errorf("not a plain file of at most %d MB", maxCache>>20)
	}
	return io.ReadAll(io.LimitReader(f, maxCache))
}

func writeAgyTurn(b *strings.Builder, t agyTurn) {
	who := ""
	switch t.Info.Role {
	case "user":
		who = "Person"
	case "assistant":
		who = "Antigravity"
	default:
		return
	}
	for _, p := range t.Parts {
		switch p.Type {
		case "text":
			writeText(b, who, p.Text)
		case "tool":
			if who == "Antigravity" {
				fmt.Fprintf(b, "[tool %s %s]\n", p.Tool, clip(string(p.State.Input), 160))
			}
		}
	}
}

// convStem is the unique-enough file stem for a digested conversation written
// into ./conversations/. Walled Antigravity caches live at <id>.own/state.json.transcript.json,
// so their parent folder names the session instead of "state".
func convStem(c conversation) string {
	base := filepath.Base(c.Path)
	if !c.Agy {
		return strings.TrimSuffix(base, ".jsonl")
	}
	stem := strings.TrimSuffix(base, ".state.json.transcript.json")
	if stem == base {
		stem = strings.TrimSuffix(base, ".transcript.json")
	}
	if stem == "state.json" || stem == "state" {
		parent := strings.TrimSuffix(filepath.Base(filepath.Dir(c.Path)), ".own")
		if parent != "" && parent != "." {
			return "agy-" + parent
		}
	}
	return "agy-" + stem
}
