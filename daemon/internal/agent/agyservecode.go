package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"sync"
)

var (
	agyCodeHashOnce sync.Once
	agyCodeHash     string
)

// AgyServeCodeHash names the Antigravity session runner's own code in this
// build: a hash of every file it ships (agyServeShipped + agySharedClaudeFiles).
func AgyServeCodeHash() string {
	agyCodeHashOnce.Do(func() {
		agySub, err := fs.Sub(agyServeFiles, "agyserve")
		if err != nil {
			panic("agyserve: embedded files: " + err.Error())
		}
		claudeSub, err := fs.Sub(claudeServeFiles, "claudeserve")
		if err != nil {
			panic("agyserve: embedded shared files: " + err.Error())
		}
		h := sha256.New()
		h.Write([]byte(codeHashOf(agySub, agyServeShipped)))
		h.Write([]byte(codeHashOf(claudeSub, agySharedClaudeFiles)))
		agyCodeHash = hex.EncodeToString(h.Sum(nil))[:16]
	})
	return agyCodeHash
}
