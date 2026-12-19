package api

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"ccmux.dev/ccmuxd/internal/store"
)

// Claude Code keeps every repo's plans in one folder, ~/.claude/plans, named
// <slug>.md. Nothing in the file says which repo it is for. The conversation
// that made it does: its transcript lines carry "slug":"<slug>"
// from the moment the plan is named (other nested "slug" fields match too,
// harmlessly: only a slug equal to a plan file name counts). A transcript that only mentions the
// file (a link, a grep) does not carry it as that field.

var (
	slugMarker = []byte(`"slug":"`)
	slugRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,200}$`)
)

// slugScan is what one transcript has been read for so far. Transcripts only
// grow, so a later read starts where this one stopped.
type slugScan struct {
	file   os.FileInfo
	offset int64
	slugs  map[string]bool
}

var transcriptSlugs = struct {
	sync.Mutex
	m map[string]*slugScan
}{m: map[string]*slugScan{}}

// planOwners maps each plan slug to the session whose conversation made it,
// for the given sessions only.
func (p DocPlaces) planOwners(sessions []store.RunnerSession) map[string]string {
	owners := map[string]string{}
	if p.Home == "" {
		return owners
	}
	projects := filepath.Join(p.Home, ".claude", "projects")
	for _, sess := range sessions {
		for _, conv := range conversationsOf(sess) {
			found, _ := filepath.Glob(filepath.Join(projects, "*", conv+".jsonl"))
			for _, file := range found {
				for slug := range slugsIn(file) {
					if _, ok := owners[slug]; !ok {
						owners[slug] = sess.ID
					}
				}
			}
		}
	}
	return owners
}

// slugsIn is the plan slugs a transcript carries. A link, or anything but a
// plain file, carries none: sessions can write near transcripts.
func slugsIn(file string) map[string]bool {
	at, err := os.Lstat(file)
	if err != nil || !at.Mode().IsRegular() {
		return nil
	}
	transcriptSlugs.Lock()
	defer transcriptSlugs.Unlock()
	prev := transcriptSlugs.m[file]
	if prev.unchanged(at) {
		return prev.slugs
	}
	scan := prev.resumeFor(at)
	if err := scan.readFrom(file, at); err != nil {
		return scan.slugs
	}
	scan.file = at
	transcriptSlugs.m[file] = scan
	return scan.slugs
}

func (prev *slugScan) unchanged(at os.FileInfo) bool {
	return prev != nil && os.SameFile(prev.file, at) &&
		prev.file.Size() == at.Size() && prev.file.ModTime().Equal(at.ModTime())
}

// resumeFor is a scan that picks up where prev stopped when at is the same
// file grown, and starts over otherwise.
func (prev *slugScan) resumeFor(at os.FileInfo) *slugScan {
	scan := &slugScan{slugs: map[string]bool{}}
	if prev == nil || !os.SameFile(prev.file, at) || at.Size() < prev.offset {
		return scan
	}
	scan.offset = prev.offset
	for s := range prev.slugs {
		scan.slugs[s] = true
	}
	return scan
}

// readFrom reads the complete lines after scan.offset, noting their slugs.
func (scan *slugScan) readFrom(file string, at os.FileInfo) error {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !os.SameFile(fi, at) {
		return errors.New("transcript changed while opening")
	}
	if _, err := f.Seek(scan.offset, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, 256<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A last line without its newline is still being written.
			return nil
		}
		scan.offset += int64(len(line))
		noteSlugs(line, scan.slugs)
	}
}

func noteSlugs(line []byte, into map[string]bool) {
	for {
		i := bytes.Index(line, slugMarker)
		if i < 0 {
			return
		}
		line = line[i+len(slugMarker):]
		end := bytes.IndexByte(line, '"')
		if end < 0 {
			return
		}
		if slug := string(line[:end]); slugRE.MatchString(slug) {
			into[slug] = true
		}
		line = line[end:]
	}
}

// ownPlans keeps the plans one of the sessions made, each under the session
// that made it.
func ownPlans(plans []recentDocView, owners map[string]string) []recentDocView {
	var out []recentDocView
	for _, d := range plans {
		if id, ok := owners[strings.TrimSuffix(d.Name, ".md")]; ok {
			d.SessionID = id
			out = append(out, d)
		}
	}
	return out
}
