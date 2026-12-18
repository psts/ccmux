package repodocs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	// MaxBytes is the maximum markdown document size (5 MB, matching sessiondoc).
	MaxBytes  = 5 << 20
	headBytes = 2048
)

var (
	ErrInvalidName = errors.New("invalid markdown filename")
	ErrNotFound    = errors.New("document not found")
	ErrTooLarge    = errors.New("document exceeds 5 MB limit")
	ErrNotUTF8     = errors.New("document is not UTF-8 text")
	ErrSymlink     = errors.New("symbolic links are not allowed in repo docs")
)

// Doc is one markdown document's metadata in a repo's docs shelf.
type Doc struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Title      string `json:"title"`
	Author     string `json:"author,omitempty"`
	Status     string `json:"status,omitempty"`
	Updated    int64  `json:"updated"`
	ModifiedAt int64  `json:"modifiedAt"`
	Size       int64  `json:"size"`
	Tracked    bool   `json:"tracked"`
}

// DocContent is a document's metadata together with its full UTF-8 content.
type DocContent struct {
	Doc
	Content string `json:"content"`
}

// ValidateName checks that name is a single plain markdown filename with no
// path separators, traversal segments, leading dot, or NUL bytes.
func ValidateName(name string) error {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\\x00") || name == ".." {
		return ErrInvalidName
	}
	if !isMarkdown(name) {
		return ErrInvalidName
	}
	return nil
}

func isMarkdown(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

// List returns all plain markdown files in the repo's docs folder, sorted
// newest-updated first. A missing docs folder returns an empty slice and nil.
func List(repoPath string, tracked bool) ([]Doc, error) {
	root, err := openDocsRoot(repoPath, tracked, false)
	if errors.Is(err, ErrNotFound) {
		return []Doc{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	entries, err := readRootDir(root)
	if err != nil {
		return nil, err
	}
	docs := make([]Doc, 0, len(entries))
	dir := Dir(repoPath, tracked)
	for _, entry := range entries {
		doc, ok := readDocEntry(root, dir, entry, tracked)
		if ok {
			docs = append(docs, doc)
		}
	}
	sortDocs(docs)
	return docs, nil
}

func readRootDir(root *os.Root) ([]fs.DirEntry, error) {
	f, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func readDocEntry(root *os.Root, dir string, entry fs.DirEntry, tracked bool) (Doc, bool) {
	name := entry.Name()
	if strings.HasPrefix(name, ".") || !isMarkdown(name) || !entry.Type().IsRegular() {
		return Doc{}, false
	}
	head, fi, err := readRegular(root, name, headBytes, false)
	if err != nil {
		return Doc{}, false
	}
	meta := ParseFrontmatter(head, name, fi.ModTime())
	return Doc{
		Name:       name,
		Path:       filepath.Join(dir, name),
		Title:      meta.Title,
		Author:     meta.Author,
		Status:     meta.Status,
		Updated:    meta.Updated,
		ModifiedAt: fi.ModTime().UnixMilli(),
		Size:       fi.Size(),
		Tracked:    tracked,
	}, true
}

func sortDocs(docs []Doc) {
	sort.Slice(docs, func(i, j int) bool {
		if docs[i].Updated != docs[j].Updated {
			return docs[i].Updated > docs[j].Updated
		}
		if docs[i].ModifiedAt != docs[j].ModifiedAt {
			return docs[i].ModifiedAt > docs[j].ModifiedAt
		}
		return docs[i].Name < docs[j].Name
	})
}

// Read reads one plain markdown file from the repo's docs folder through an
// os.Root, rejecting symlinks, non-UTF-8 content, and files over 5 MB.
func Read(repoPath string, tracked bool, name string) (DocContent, error) {
	if err := ValidateName(name); err != nil {
		return DocContent{}, err
	}
	root, err := openDocsRoot(repoPath, tracked, false)
	if err != nil {
		return DocContent{}, err
	}
	defer root.Close()
	data, fi, err := readRegular(root, name, MaxBytes, true)
	if err != nil {
		return DocContent{}, err
	}
	if !utf8.Valid(data) {
		return DocContent{}, ErrNotUTF8
	}
	head := data
	if len(head) > headBytes {
		head = head[:headBytes]
	}
	meta := ParseFrontmatter(head, name, fi.ModTime())
	return DocContent{
		Doc: Doc{
			Name:       name,
			Path:       filepath.Join(Dir(repoPath, tracked), name),
			Title:      meta.Title,
			Author:     meta.Author,
			Status:     meta.Status,
			Updated:    meta.Updated,
			ModifiedAt: fi.ModTime().UnixMilli(),
			Size:       int64(len(data)),
			Tracked:    tracked,
		},
		Content: string(data),
	}, nil
}

// Save writes content as a new plain markdown file inside the repo's docs
// folder without overwriting existing files. When !tracked, .git/info/exclude
// is ensured first. Minimal YAML frontmatter is prepended if absent.
func Save(repoPath string, tracked bool, desiredName, content string, meta SaveMeta) (Doc, error) {
	if int64(len(content)) > MaxBytes {
		return Doc{}, ErrTooLarge
	}
	if !utf8.ValidString(content) {
		return Doc{}, ErrNotUTF8
	}
	if !tracked {
		if err := EnsureExcluded(repoPath); err != nil {
			return Doc{}, err
		}
	}
	root, err := openDocsRoot(repoPath, tracked, true)
	if err != nil {
		return Doc{}, err
	}
	defer root.Close()
	base := sanitizeBase(desiredName)
	now := time.Now()
	body := WithFrontmatter(content, base+".md", meta, now)
	if int64(len(body)) > MaxBytes {
		return Doc{}, ErrTooLarge
	}
	savedName, err := writeAtomicUnique(root, base, []byte(body))
	if err != nil {
		return Doc{}, err
	}
	return docAfterSave(root, Dir(repoPath, tracked), savedName, body, tracked, now)
}

func docAfterSave(root *os.Root, dir, name, body string, tracked bool, fallback time.Time) (Doc, error) {
	fi, err := root.Lstat(name)
	mod := fallback
	size := int64(len(body))
	if err == nil {
		mod = fi.ModTime()
		size = fi.Size()
	}
	head := []byte(body)
	if len(head) > headBytes {
		head = head[:headBytes]
	}
	meta := ParseFrontmatter(head, name, mod)
	return Doc{
		Name:       name,
		Path:       filepath.Join(dir, name),
		Title:      meta.Title,
		Author:     meta.Author,
		Status:     meta.Status,
		Updated:    meta.Updated,
		ModifiedAt: mod.UnixMilli(),
		Size:       size,
		Tracked:    tracked,
	}, nil
}

// Delete removes a plain markdown file inside the repo's docs folder,
// refusing symlinks and non-markdown files.
func Delete(repoPath string, tracked bool, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	root, err := openDocsRoot(repoPath, tracked, false)
	if err != nil {
		return err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return ErrSymlink
	}
	if !fi.Mode().IsRegular() {
		return ErrInvalidName
	}
	return root.Remove(name)
}

// openDocsRoot opens repoPath's docs dir through os.Root, verifying every
// component is a real directory (never a symlink).
func openDocsRoot(repoPath string, tracked, create bool) (*os.Root, error) {
	repoRoot, err := os.OpenRoot(repoPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	defer repoRoot.Close()
	rel := relDir(tracked)
	if err := ensureRealDirs(repoRoot, rel, create); err != nil {
		return nil, err
	}
	return repoRoot.OpenRoot(rel)
}

func ensureRealDirs(repoRoot *os.Root, rel string, create bool) error {
	parts := strings.Split(rel, string(filepath.Separator))
	cur := ""
	for _, p := range parts {
		cur = filepath.Join(cur, p)
		if err := ensureOneDir(repoRoot, cur, create); err != nil {
			return err
		}
	}
	return nil
}

func ensureOneDir(repoRoot *os.Root, rel string, create bool) error {
	if create {
		if err := repoRoot.Mkdir(rel, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	fi, err := repoRoot.Lstat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return ErrSymlink
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", rel)
	}
	return nil
}

func lstatRegular(root *os.Root, name string) (fs.FileInfo, error) {
	at, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if at.Mode()&fs.ModeSymlink != 0 {
		return nil, ErrSymlink
	}
	if !at.Mode().IsRegular() {
		return nil, ErrInvalidName
	}
	return at, nil
}

func readRegular(root *os.Root, name string, limit int64, strictSize bool) ([]byte, fs.FileInfo, error) {
	at, err := lstatRegular(root, name)
	if err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(fi, at) {
		return nil, nil, ErrSymlink
	}
	return readBounded(f, fi, limit, strictSize)
}

func readBounded(f *os.File, fi fs.FileInfo, limit int64, strictSize bool) ([]byte, fs.FileInfo, error) {
	readCap := limit
	if strictSize {
		readCap = limit + 1
	}
	b, err := io.ReadAll(io.LimitReader(f, readCap))
	if err != nil {
		return nil, nil, err
	}
	if strictSize && int64(len(b)) > limit {
		return nil, nil, ErrTooLarge
	}
	return b, fi, nil
}

func isSlugRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
}

func sanitizeBase(desired string) string {
	base := filepath.Base(strings.TrimSpace(desired))
	if isMarkdown(base) {
		base = base[:len(base)-len(filepath.Ext(base))]
	}
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(base) {
		if isSlugRune(r) {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 80 {
		out = strings.TrimRight(out[:80], "-")
	}
	if out == "" {
		return "doc"
	}
	return out
}

func writeAtomicUnique(root *os.Root, base string, data []byte) (string, error) {
	tmp, err := writeTempInRoot(root, data)
	if err != nil {
		return "", err
	}
	defer root.Remove(tmp)
	for i := 1; i <= 1000; i++ {
		name := base + ".md"
		if i > 1 {
			name = fmt.Sprintf("%s-%d.md", base, i)
		}
		err := root.Link(tmp, name)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("too many documents with the same name")
}

func writeTempInRoot(root *os.Root, data []byte) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	tmp := ".tmp-" + hex.EncodeToString(raw[:])
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		root.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		root.Remove(tmp)
		return "", err
	}
	return tmp, nil
}
