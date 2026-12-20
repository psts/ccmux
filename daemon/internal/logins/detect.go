package logins

import (
	"net/url"
	"slices"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// PickForm chooses the first complete, single-step login form candidate from
// chrome-pool's inspect output. Two-step forms are skipped because chrome-pool
// only fills single-page forms.
func PickForm(res InspectResult) (store.LoginForm, bool) {
	for _, f := range res.Forms {
		if f.TwoStep {
			continue
		}
		u, errU := checkText("the user name's field", f.UsernameSelector, maxSelector)
		p, errP := checkText("the password's field", f.PasswordSelector, maxSelector)
		s, errS := checkText("the form's button", f.SubmitSelector, maxSelector)
		if errU == nil && errP == nil && errS == nil && u != "" && p != "" && s != "" {
			return store.LoginForm{UsernameSelector: u, PasswordSelector: p, SubmitSelector: s}, true
		}
	}
	return store.LoginForm{}, false
}

// PickSignedIn chooses the check URL and signed-in selector from chrome-pool's
// inspect output of a signed-in page. A non-empty second return value explains
// in plain words why detection could not finish.
func PickSignedIn(loginAddress string, res InspectResult) (store.LoginCheck, string) {
	if res.HasPasswordInput && stillOnLoginPage(loginAddress, res.URL) {
		return store.LoginCheck{}, "it looks like you are still on the login page (a password box is visible). Finish signing in on the server's screen, then try again"
	}
	sel := bestLandmark(res.Landmarks)
	if sel == "" {
		return store.LoginCheck{}, "could not automatically find what shows you are signed in on this page; you can set a selector under Edit -> Advanced"
	}
	return store.LoginCheck{URL: checkURLFor(loginAddress, res.URL), SignedInSelector: sel}, ""
}

// bestLandmark returns the highest-scored valid selector that is not a
// sign-in or sign-up prompt.
func bestLandmark(list []InspectLandmark) string {
	var best string
	bestScore := 0
	found := false
	for _, lm := range list {
		sel, err := checkText("what shows that someone is signed in", lm.Selector, maxSelector)
		if err != nil || sel == "" || isLoginPrompt(lm) {
			continue
		}
		if !found || lm.Score > bestScore {
			best, bestScore, found = sel, lm.Score, true
		}
	}
	return best
}

var loginPromptWords = []string{
	"log in", "login", "sign in", "signin", "sign up", "signup",
	"register", "create account", "forgot password",
}

func isLoginPrompt(lm InspectLandmark) bool {
	blob := strings.ToLower(lm.Text + " " + lm.AriaLabel)
	return slices.ContainsFunc(loginPromptWords, func(w string) bool {
		return strings.Contains(blob, w)
	})
}

var loginPathSegments = []string{"login", "signin", "sign-in", "log-in", "logon"}

func stillOnLoginPage(loginAddress, inspectedURL string) bool {
	if strings.TrimSpace(inspectedURL) == "" || samePage(loginAddress, inspectedURL) {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(inspectedURL))
	if err != nil {
		return false
	}
	for _, seg := range strings.Split(strings.ToLower(u.Path), "/") {
		if slices.Contains(loginPathSegments, seg) {
			return true
		}
	}
	return false
}

func samePage(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Host, ub.Host) &&
		strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}

func checkURLFor(loginAddress, inspectedURL string) string {
	clean, err := checkAddress("the page that shows who is signed in", inspectedURL)
	if err != nil {
		return ""
	}
	u, err := url.Parse(clean)
	if err != nil {
		return ""
	}
	u.RawQuery, u.Fragment = "", ""
	candidate := u.String()
	if samePage(loginAddress, candidate) {
		return ""
	}
	return candidate
}
