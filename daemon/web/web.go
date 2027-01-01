// Package web embeds the ccmux web lens (a no-build xterm.js client + PWA) so the
// daemon serves the whole UI — shell, service worker, manifest, icons — from its
// single binary.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"strings"
	"time"
)

//go:embed index.html old.html dom.js identity.js settingsmodal.js settingsllm.js settingsllmedit.js settingsaccounts.js settingsharness.js settingsharnesses.js settingsharnessrules.js settingsagents.js retry.js app.js route.js pagewin.js touchscroll.js drawerswipe.js agentchat.js notes.js scratchpad.js board.js tasklist.js taskview.js tasks.js sidebarresize.js tasksettings.js settingssandbox.js settingstunnels.js settingspublic.js owns.js agentcaps.js agentmodal.js peers.js push.js paste.js keys.js flash.js windowwake.js update.js sw.js style.css settings.css tasks.css manifest.webmanifest vendor icons threads.webmanifest threads.css threads.js threadview.js threadmodel.js threadgauge.js threadteam.js threadstream.js threadwork.js threadmd.js threaddoc.js threaddoccards.js threaddocctl.js threadimage.js threadattach.js threadpending.js threadcmds.js threadcaps.js threadcapsview.js threadcapsctl.js threadsandbox.js threadsandboxctl.js threadtasks.js threadtodo.js threadtodoview.js threadtodo.css threaddash.js threaddashctl.js threaddash.css threadsideprefs.js threadsidectl.js threadpast.js threadgroups.js threadgroupsctl.js threadnewrepo.js threadhostnames.js threadhostnamesctl.js threaddevserver.js threaddevserverctl.js threadowns.js threadmanage.js threadrepoctl.js threadagentsctl.js threadpublic.js threadpublicctl.js threadkeys.js threadkeysctl.js threadlogins.js threadloginsform.js threadloginsctl.js threadkeyasks.js threadkeyasksctl.js threadloginasks.js threadloginasksctl.js threadkeysvalue.js threadpasskeys.js threadpasskeysctl.js threadclipboard.js threadnotesctl.js threadedit.js threadlive.js threadmention.js threadtheme.js threadadvisor.js threadearlier.js threadwindow.js threadolder.js threadfollow.js threadclean.js threadshell.js threadpill.js threadcommits.js threadphone.js threadpeers.js threadpeersctl.js threadboard.js threadboardctl.js threadboard.css
var Files embed.FS

// Build names this exact set of lens files: a short hash of every embedded
// file. A page learns the build it booted with from /build.js and the build
// the daemon serves now from /v1/health, and when the two differ it moves onto
// the new one (update.js). A hash, not the daemon's version, so a deploy that
// leaves the lens alone does not reload anybody.
var Build = hashFiles(Files)

func init() {
	// http.FileServer types responses via mime.TypeByExtension; register the
	// manifest type so browsers accept /manifest.webmanifest.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

func hashFiles(fsys fs.FS) string {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		// Embedded files cannot go missing at run time; a failure here is a
		// broken build, and a lens that never learns of updates is the cost.
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// oldThreads is where the thread page was until it became the page at "/".
// Saved links, the installed Threads app and notifications already on phones
// still name it.
const oldThreads = "/threads.html"

// toThreads sends such an address to "/", its query kept. Not a permanent
// redirect: a browser would hold on to that for good.
func toThreads(w http.ResponseWriter, r *http.Request) {
	to := "/"
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusFound)
}

// Handler serves the lens: the embedded files plus /build.js. Every answer
// carries Build as its ETag with no-cache, so a browser asks "still this
// build?" on every load and gets a 304 instead of the bytes when nothing
// changed. The service worker caches nothing (sw.js), so this is the only
// cache, and a deploy lands on the very next load.
func Handler() http.Handler {
	files := http.FileServerFS(Files)
	etag := `"` + Build + `"`
	buildJS := fmt.Sprintf("window.ccmuxBuild = %q;\n", Build)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", etag)
		// No page may show the lens in a frame: a session could lay its own page
		// over "Allow once" and have a person's click there answer its ask. The
		// answer's Origin check does not see that, since the click is the lens's.
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		if r.URL.Path == oldThreads {
			toThreads(w, r)
			return
		}
		if r.URL.Path == "/build.js" {
			http.ServeContent(w, r, "build.js", time.Time{}, strings.NewReader(buildJS))
			return
		}
		files.ServeHTTP(w, r)
	})
}
