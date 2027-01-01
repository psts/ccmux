package buscontext

// The repo's dev server, for a session that may drive it (Reader.DevServer:
// the repo's main session, its co-workers and its helpers). ccmux runs one
// server per repo, for the person and every session alike; a session that
// starts its own in the background makes a second one, which dies with the
// session and takes the repo's port. So every form says it, the shortest
// included: a session that was never told does not look for the tool.

const devServerFull = "\n\nDEV SERVER: ccmux runs this repo's dev server, one for the person and every session of the repo; it keeps running when your session restarts. " +
	"Use the dev_server tool: status and log to look, start, restart and stop to change it. " +
	"Never start a dev server of your own in the background.\n"

const devServerShort = "\n\nDEV SERVER: run by ccmux for this repo. Use the dev_server tool (status, log, start, restart, stop); never start your own in the background.\n"

func devServerParagraph(r Reader, full bool) string {
	switch {
	case !r.DevServer:
		return ""
	case full:
		return devServerFull
	}
	return devServerShort
}

func devServerSection(r Reader) string {
	if !r.DevServer {
		return ""
	}
	return "\n\nDev server: ccmux runs this repo's, one for everybody. Use the dev_server tool (status, log, start, restart, stop); never start your own in the background.\n"
}
