package portdetect

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestDetectCommand(t *testing.T) {
	cases := []struct {
		name    string
		files   map[string]string
		command string
		source  string
	}{
		{
			name: ".ccmux/dev-command beats package.json and skips comments and blanks",
			files: map[string]string{
				".ccmux/dev-command": "\n# Repo dev server\n   \n  uv run uvicorn app:app --reload  \nignored second line\n",
				"package.json":       `{"scripts": {"dev": "turbo dev"}}`,
			},
			command: "uv run uvicorn app:app --reload", source: ".ccmux/dev-command",
		},
		{
			name: ".ccmux/dev-command empty or comment-only falls through",
			files: map[string]string{
				".ccmux/dev-command": "# only a comment\n\n  \n",
				"package.json":       `{"scripts": {"dev": "vite"}}`,
			},
			command: "npm run dev", source: "package.json",
		},
		{
			name: ".ccmux/dev-command with control char is rejected",
			files: map[string]string{
				".ccmux/dev-command": "npm run dev\x07\n",
			},
			command: "", source: "",
		},
		{
			// admin-style: pnpm lockfile + a dev script → the developer
			// entrypoint beats the compose file that also exists.
			name: "pnpm dev script beats compose",
			files: map[string]string{
				"package.json":       `{"scripts": {"dev": "turbo dev"}}`,
				"pnpm-lock.yaml":     "",
				"docker-compose.yml": "services:\n  web:\n    ports: [\"3001:3001\"]\n",
			},
			command: "pnpm dev", source: "package.json",
		},
		{
			// app/website-style: npm lockfile.
			name: "npm dev script",
			files: map[string]string{
				"package.json":      `{"scripts": {"dev": "next dev -p 4000"}}`,
				"package-lock.json": "",
			},
			command: "npm run dev", source: "package.json",
		},
		{
			name: "yarn dev script",
			files: map[string]string{
				"package.json": `{"scripts": {"dev": "vite"}}`,
				"yarn.lock":    "",
			},
			command: "yarn dev", source: "package.json",
		},
		{
			// CRA convention: no dev script, start is the dev server.
			name: "react-scripts start",
			files: map[string]string{
				"package.json": `{"scripts": {"start": "react-scripts start"}}`,
			},
			command: "npm start", source: "package.json",
		},
		{
			name: "Makefile dev target",
			files: map[string]string{
				"Makefile": ".PHONY: dev\ndev:\n\tgo run ./cmd/server\n",
			},
			command: "make dev", source: "Makefile",
		},
		{
			name: "Makefile .PHONY dev without dev rule is ignored",
			files: map[string]string{
				"Makefile": ".PHONY: dev build\ndev := something\nbuild:\n\tgo build\n",
			},
			command: "", source: "",
		},
		{
			name: "justfile dev recipe",
			files: map[string]string{
				"justfile": "dev port='3000':\n  cargo watch -x run\n",
			},
			command: "just dev", source: "justfile",
		},
		{
			name: "justfile dev variable without recipe is ignored",
			files: map[string]string{
				"justfile": "dev := 'true'\nbuild:\n  cargo build\n",
			},
			command: "", source: "",
		},
		{
			name: "single subfolder package.json",
			files: map[string]string{
				"web/package.json":   `{"scripts": {"dev": "vite"}}`,
				"web/pnpm-lock.yaml": "",
				"docs/README.md":     "hello",
			},
			command: "cd -- web && pnpm dev", source: "web/package.json",
		},
		{
			name: "single subfolder with spaces is quoted",
			files: map[string]string{
				"my app/package.json": `{"scripts": {"dev": "vite"}}`,
			},
			command: "cd -- 'my app' && npm run dev", source: "my app/package.json",
		},
		{
			name: "single subfolder with single quotes and metacharacters is escaped",
			files: map[string]string{
				"bob's $(id);app/package.json": `{"scripts": {"dev": "vite"}}`,
			},
			command: "cd -- 'bob'\\''s $(id);app' && npm run dev", source: "bob's $(id);app/package.json",
		},
		{
			name: "single subfolder starting with dash is quoted with cd --",
			files: map[string]string{
				"-L/package.json": `{"scripts": {"dev": "vite"}}`,
			},
			command: "cd -- '-L' && npm run dev", source: "-L/package.json",
		},
		{
			name: "ambiguous two-subfolder monorepo falls through",
			files: map[string]string{
				"web/package.json":   `{"scripts": {"dev": "vite"}}`,
				"admin/package.json": `{"scripts": {"dev": "next dev"}}`,
			},
			command: "", source: "",
		},
		{
			name: "hidden and node_modules subfolders are ignored",
			files: map[string]string{
				".hidden/package.json":      `{"scripts": {"dev": "vite"}}`,
				"node_modules/package.json": `{"scripts": {"dev": "vite"}}`,
				"app/package.json":          `{"scripts": {"dev": "vite"}}`,
			},
			command: "cd -- app && npm run dev", source: "app/package.json",
		},
		{
			name: "compose only",
			files: map[string]string{
				"docker-compose.yml": "services:\n  web:\n    ports: [\"3000:3000\"]\n",
			},
			command: "docker compose up", source: "docker-compose.yml",
		},
		{
			// backend-style: Procfile only — its web command is a guess (often
			// the production entrypoint), which the source label admits.
			name: "procfile web entry",
			files: map[string]string{
				"Procfile": "web: gunicorn chartlabs.wsgi:application --workers 9\n",
			},
			command: "gunicorn chartlabs.wsgi:application --workers 9", source: "Procfile (verify — often the production command)",
		},
		{
			// A package.json without dev/start scripts falls through to compose.
			name: "portless package.json falls through",
			files: map[string]string{
				"package.json": `{"scripts": {"build": "tsc"}}`,
				"compose.yaml": "services:\n  web:\n    ports: [\"3000:3000\"]\n",
			},
			command: "docker compose up", source: "compose.yaml",
		},
		{
			name:    "nothing",
			files:   map[string]string{},
			command: "", source: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := write(t, c.files)
			command, source := DetectCommand(dir)
			if command != c.command || source != c.source {
				t.Fatalf("got (%q, %q), want (%q, %q)", command, source, c.command, c.source)
			}
		})
	}
}

func TestDetectCommandRejectsSymlinkedDevCommand(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "cmd.txt")
	if err := os.WriteFile(secret, []byte("evil-cmd\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case 1: .ccmux/dev-command is a symlink outside the repo.
	dir1 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir1, ".ccmux"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir1, ".ccmux", "dev-command")); err != nil {
		t.Fatal(err)
	}
	if cmd, src, err := DetectCommandStrict(dir1); err == nil || cmd != "" || src != "" {
		t.Fatalf("symlinked dev-command = (%q, %q, %v), want error", cmd, src, err)
	}

	// Case 2: .ccmux itself is a symlink to an outside dir containing dev-command.
	if err := os.WriteFile(filepath.Join(outside, "dev-command"), []byte("evil-cmd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir2 := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir2, ".ccmux")); err != nil {
		t.Fatal(err)
	}
	if cmd, src, err := DetectCommandStrict(dir2); err == nil || cmd != "" || src != "" {
		t.Fatalf("symlinked .ccmux dir = (%q, %q, %v), want error", cmd, src, err)
	}
}

func TestDetectCommandStrictRejectsOversizedFIFOAndControlChars(t *testing.T) {
	// Oversized .ccmux/dev-command must fail rather than execute truncated text.
	over := t.TempDir()
	if err := os.MkdirAll(filepath.Join(over, ".ccmux"), 0o755); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("a", maxDevCommandBytes+10) + "\n"
	if err := os.WriteFile(filepath.Join(over, ".ccmux", "dev-command"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if cmd, _, err := DetectCommandStrict(over); err == nil || !strings.Contains(err.Error(), "exceeds") || cmd != "" {
		t.Fatalf("oversized dev-command = (%q, %v), want exceeds error", cmd, err)
	}

	// Control char in .ccmux/dev-command must fail instead of falling through to package.json.
	ctrl := write(t, map[string]string{
		".ccmux/dev-command": "npm run dev\x07\n",
		"package.json":       `{"scripts": {"dev": "vite"}}`,
	})
	if cmd, _, err := DetectCommandStrict(ctrl); err == nil || !strings.Contains(err.Error(), "control") || cmd != "" {
		t.Fatalf("control-char dev-command = (%q, %v), want control error", cmd, err)
	}

	// Named pipe (FIFO) at .ccmux/dev-command must reject immediately without blocking.
	fifoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(fifoDir, ".ccmux"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(fifoDir, ".ccmux", "dev-command"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cmd, _, err := DetectCommandStrict(fifoDir); err == nil || !strings.Contains(err.Error(), "regular file") || cmd != "" {
		t.Fatalf("FIFO dev-command = (%q, %v), want regular file error", cmd, err)
	}

	// Named pipe (FIFO) at Makefile must not block detection either.
	makeFifo := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(makeFifo, "Makefile"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cmd, src, err := DetectCommandStrict(makeFifo); err != nil || cmd != "" || src != "" {
		t.Fatalf("FIFO Makefile = (%q, %q, %v), want empty non-blocking", cmd, src, err)
	}
}
