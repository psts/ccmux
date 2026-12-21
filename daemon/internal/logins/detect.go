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
		return store.LoginCheck{}, "could not find a log out button or link on this page, which is how ccmux tells that you are signed in. If you are signed in, open the page or menu that has it and try again, or set a selector under Edit -> Advanced"
	}
	return store.LoginCheck{URL: checkURLFor(loginAddress, res.URL), SignedInSelector: sel}, ""
}

// sharedSelector is chrome-pool's score for a sign-out landmark whose
// selector also matches other elements of the page, so it could match a
// signed-out page too.
const sharedSelector = 95

// bestLandmark returns the highest-scored valid selector of a way to sign
// out, the only thing taken as proof that someone is signed in. Whatever
// else chrome-pool names (a header, an account link, "Cookie settings") is
// there on a signed-out page too, some of it with a high score, and its
// status says signed_in wherever the saved selector is found.
func bestLandmark(list []InspectLandmark) string {
	best, bestScore := "", 0
	for _, lm := range list {
		sel, err := checkText("what shows that someone is signed in", lm.Selector, maxSelector)
		if err != nil || sel == "" || lm.Score == sharedSelector || !isSignOut(lm) {
			continue
		}
		if best == "" || lm.Score > bestScore {
			best, bestScore = sel, lm.Score
		}
	}
	return best
}

// Words on what signs out, and on what is there for someone who is not
// signed in. chrome-pool knows only the English ones, so its score says
// nothing about a Swedish site.
var (
	signOutWords = []string{"log out", "logout", "log off", "logoff", "sign out", "signout", "logga ut"}
	signInWords  = []string{
		"log in", "login", "sign in", "signin", "sign up", "signup",
		"register", "create account", "forgot password",
		"logga in", "registrera", "skapa konto", "bli medlem",
	}
)

// isSignOut says whether a landmark signs out. What a person reads on it
// decides; its id and link count only where it has no words (an icon). A
// link's query is left out: "/login?next=/logout" signs in.
func isSignOut(lm InspectLandmark) bool {
	words := lm.Text + " " + lm.AriaLabel
	if strings.TrimSpace(words) == "" {
		path, _, _ := strings.Cut(lm.Href, "?")
		words = lm.ID + " " + lm.DataTestID + " " + path
	}
	words = strings.NewReplacer("-", " ", "_", " ").Replace(strings.ToLower(words))
	words = strings.Join(strings.Fields(words), " ")
	has := func(w string) bool { return strings.Contains(words, w) }
	return slices.ContainsFunc(signOutWords, has) && !slices.ContainsFunc(signInWords, has)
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
