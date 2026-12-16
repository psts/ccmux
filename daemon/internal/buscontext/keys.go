package buscontext

import "strings"

// keysUse is how a session uses its keys. The quotes are the trap: "$NAME"
// outside them is expanded by the session's own shell, where it is empty.
const keysUse = `Run ccmuxd with-keys NAME -- sh -c '... "$NAME" ...' (single quotes: $NAME is set only inside the command; several names may come before --). ` +
	"Never print a value or save it in a file."

// keysParagraph tells a session which API keys it may use, by name: with
// what each is for while notes, else the names on one line. Empty without
// keys.
func keysParagraph(r Reader, notes bool) string {
	if len(r.Keys) == 0 {
		return ""
	}
	if !notes {
		names := make([]string, 0, len(r.Keys))
		for _, k := range r.Keys {
			names = append(names, k.called())
		}
		return "\n\nKEYS you may use (names only). " + keysUse + " ccmuxd with-keys -list says what each is for: " + strings.Join(names, ", ") + ".\n"
	}
	return "\n\nKEYS: API keys this session may use. You are told the names, never the values. " + keysUse +
		" ccmuxd with-keys -list shows the list as it is now.\n" + keyLines(r.Keys)
}

func keysSection(r Reader) string {
	if len(r.Keys) == 0 {
		return ""
	}
	return "\n\nKeys this session may use (ccmuxd with-keys NAME -- command):\n" + keyLines(r.Keys)
}

// called is a key's name, with the mark of one that a person allows each
// use of: its command waits, so a session does better to know before.
func (k Key) called() string {
	if k.Ask {
		return k.Name + " (asks a person first)"
	}
	return k.Name
}

func keyLines(list []Key) string {
	var b strings.Builder
	for _, k := range list {
		b.WriteString("- " + k.called())
		if k.Note != "" {
			b.WriteString(": " + k.Note)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// secretsRule ends the shared folder's paragraph: where a secret goes.
func secretsRule(r Reader) string {
	if r.CanUseKeys {
		return "A secret is best kept as a key (your human adds it under Keys in ccmux, sessions use it with ccmuxd with-keys); .env works too. Never put one in notes or memory."
	}
	return "Secrets go in .env, never in notes or memory."
}
