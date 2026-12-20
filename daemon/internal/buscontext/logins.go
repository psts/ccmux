package buscontext

import "strings"

// Login is one saved site login the reader may use: what it is called and
// the site it is for. Nothing of what it is signed in with is ever here.
type Login struct {
	Name string `json:"name"`
	Site string `json:"site,omitempty"`
	Ask  bool   `json:"ask,omitempty"` // a person allows each session's use
}

// called is a login's name, with the mark of one a person allows first:
// its use waits, so a session does better to know before.
func (l Login) called() string {
	if l.Ask {
		return l.Name + " (asks a person first)"
	}
	return l.Name
}

func loginNames(list []Login) string {
	names := make([]string, 0, len(list))
	for _, l := range list {
		names = append(names, l.called())
	}
	return strings.Join(names, ", ")
}

// loginsParagraph tells a session which saved logins it may use, by name
// only, in every form: it is one line, and a session that was never told
// it has a login would open a browser that is signed in to nothing. Empty
// without logins.
func loginsParagraph(r Reader) string {
	if len(r.Logins) == 0 {
		return ""
	}
	return "\n\nLOGINS: sites a person has signed in to for you, each a browser of its own. Get one with the login tool (action use, name), give it back with release; never ask for or type a password: " + loginNames(r.Logins) + ".\n"
}

// loginsSection is the list_peers footer's form, with each login's site.
func loginsSection(r Reader) string {
	if len(r.Logins) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nSaved logins this session may use (login tool: use NAME, release NAME):\n")
	for _, l := range r.Logins {
		b.WriteString("- " + l.called())
		if l.Site != "" {
			b.WriteString(": " + l.Site)
		}
		b.WriteString("\n")
	}
	return b.String()
}
