package agent

import (
	"io/fs"
	"sync"
)

var (
	srtCodeHashOnce sync.Once
	srtCodeHash     string
)

// SrtWrapCodeHash returns a deterministic short hash of every embedded file in
// srtWrapShipped (names and contents). Used to detect when a daemon build ships
// an updated sandbox wrapper.
func SrtWrapCodeHash() string {
	srtCodeHashOnce.Do(func() {
		sub, err := fs.Sub(srtWrapFiles, "srtwrap")
		if err != nil {
			panic("srtwrap: embedded files: " + err.Error())
		}
		srtCodeHash = codeHashOf(sub, srtWrapShipped)
	})
	return srtCodeHash
}
