package llmproxy

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
)

// Candidate resolution: which accounts may answer one pane's request, and in
// what order. Three tiers, most specific first.
//
//  1. The pane's own override, when it has one, is always tried first.
//  2. The harness recorded on the pane contributes the rest: every account
//     whose KIND it declared it can talk to, in the harness's own account
//     order when it set one, else in the order the accounts are configured.
//  3. A pane with no recorded harness (a plain shell, a tool started by
//     hand) has no declaration to filter on, so it follows the default
//     account and fails over only within that account's own kind.
//
// Health orders the result last: a limited or rejected account sinks to the
// back without being dropped, so a lifted limit still gets a chance.

// Request dialects. Every account's upstream understands exactly one:
// "codex" accounts answer OpenAI's Responses API, every other kind answers
// Anthropic's Messages API. A failover replay may only be re-aimed at an
// account speaking the SAME dialect as the request was built for. Crossing
// that line would hand the second upstream a body it cannot parse along with
// a credential it should never see, which is why this is enforced here (and
// again per attempt in poolTransport) rather than left to the kind checkboxes.
const (
	dialectMessages  = "messages"
	dialectResponses = "responses"
)

func dialectOf(kind string) string {
	if kind == "codex" {
		return dialectResponses
	}
	return dialectMessages
}

// KindAllowed is THE harness/account compatibility rule, read from a
// harness's declared account kinds: empty means any kind EXCEPT the two
// per-pane ones. A codex account's upstream answers another dialect
// entirely, and a meridian account is a Claude Code loop that a hand-started
// claude must not ride, so neither is something a harness gets by default —
// it has to say so.
func KindAllowed(kinds []string, kind string) bool {
	if len(kinds) == 0 {
		return kind != "codex" && kind != KindMeridian
	}
	return slices.Contains(kinds, kind)
}

// PaneHarness reports what the harness recorded on a pane may use: the
// account kinds it declared and its custom account order (empty = follow the
// configured order). known is false for a pane ccmux did not start under a
// named harness, which is a different routing class, not merely an
// undeclared one — see tier 3 above.
type PaneHarness func(paneID string) (kinds, order []string, known bool)

// SetPaneHarness wires the pane-to-harness lookup. The proxy resolves routing
// per request and the manager owns pane state, so this stays a hook rather
// than an import: llmproxy must not depend on the manager it is called from.
func (s *Service) SetPaneHarness(fn PaneHarness) { s.harnessFor = fn }

func (s *Service) harnessOf(paneID string) (kinds, order []string, known bool) {
	if s.harnessFor == nil {
		return nil, nil, false
	}
	return s.harnessFor(paneID)
}

// routeState is everything the settings table has to say about routing, read
// once. Resolution is pure from here on, which is what lets PaneOrders answer
// for every pane on three reads instead of three per pane.
type routeState struct {
	accounts   []Account
	paneRoutes map[string]string
	global     string
}

func (s *Service) readRouteState() (routeState, error) {
	accs, err := s.Accounts()
	if err != nil {
		return routeState{}, err
	}
	routes, err := s.PaneRoutes()
	if err != nil {
		return routeState{}, err
	}
	global, err := s.Route()
	if err != nil {
		return routeState{}, err
	}
	return routeState{accounts: accs, paneRoutes: routes, global: global}, nil
}

// candidatesFor builds the ordered pool for one pane. Never empty: the last
// resort is the default account, which with nothing configured is the direct
// Anthropic pass-through.
// The bool reports that the HEAD is the built-in pass-through rather than a
// configured account. Decided here, where the pool is actually built: the
// handler used to re-derive it from the route, which is wrong for any pane
// that resolves at tier 2 — harnessPool runs BEFORE defaultPool is consulted,
// so a pane on a real keyless account with no Default account picked was
// announced as being on the pass-through.
func (s *Service) candidatesFor(paneID string) ([]Account, bool, error) {
	st, err := s.readRouteState()
	if err != nil {
		return nil, false, err
	}
	return s.candidatesIn(st, paneID)
}

// PaneOrders resolves many panes against one read of the settings, for the
// lenses that show a pane's failover chain without asking per pane. It
// returns the orders AND the per-pane failures.
//
// The failures are returned, not just logged, because a pane missing from
// the order map renders in both lenses exactly like a pane with a
// one-account chain: a pane that will 502 on its next request looked
// ordinary, and the only record of why was a daemon log neither lens shows.
// One pane's broken routing must still not blank the chain for the others.
func (s *Service) PaneOrders(paneIDs []string) (orders map[string][]string, failures map[string]string, err error) {
	if s.remote != nil {
		orders, failures, err := s.remote.PaneOrders(context.Background(), paneIDs)
		if err == nil {
			return orders, failures, nil
		}
		remoteDown("the panes' routes", err)
	}
	st, err := s.readRouteState()
	if err != nil {
		return nil, nil, err
	}
	orders = make(map[string][]string, len(paneIDs))
	failures = map[string]string{}
	for _, id := range paneIDs {
		pool, _, err := s.candidatesIn(st, id)
		if err != nil {
			log.Printf("llm: pane %s: routing unresolved: %v", id, err)
			failures[id] = err.Error()
			continue
		}
		orders[id] = accountNames(pool)
	}
	return orders, failures, nil
}

func accountNames(pool []Account) []string {
	names := make([]string, 0, len(pool))
	for _, a := range pool {
		names = append(names, a.Name)
	}
	return names
}

// PoolAllKeyed reports whether every account in paneID's resolved LLM pool
// holds its own key (no pass-through account). Callers creating a pane before
// it is persisted pass the pane's resolved harness rules (kinds, order, known)
// directly so tier-2 routing is evaluated accurately without waiting for the
// pane row to exist.
func (s *Service) PoolAllKeyed(paneID string, kinds, order []string, known bool) (bool, error) {
	st, err := s.readRouteState()
	if err != nil {
		return false, err
	}
	return s.poolAllKeyedIn(st, paneID, kinds, order, known)
}

// PoolAllKeyedForRoute evaluates PoolAllKeyed as if paneID's pane route were
// set to route ("" for no override), without mutating llm_pane_routes. Used
// during BuildSpec so a starting/restarting session gets the right auth
// placeholder for its target account before syncPaneRoute commits the route.
func (s *Service) PoolAllKeyedForRoute(paneID, route string, kinds, order []string, known bool) (bool, error) {
	st, err := s.readRouteState()
	if err != nil {
		return false, err
	}
	route = strings.TrimSpace(route)
	if route != "" && findAccount(st.accounts, route) == nil {
		return false, fmt.Errorf("pane route %q %w", route, ErrUnknownAccount)
	}
	routes := make(map[string]string, len(st.paneRoutes)+1)
	for k, v := range st.paneRoutes {
		routes[k] = v
	}
	if route == "" {
		delete(routes, paneID)
	} else {
		routes[paneID] = route
	}
	st.paneRoutes = routes
	return s.poolAllKeyedIn(st, paneID, kinds, order, known)
}

func (s *Service) poolAllKeyedIn(st routeState, paneID string, kinds, order []string, known bool) (bool, error) {
	pool, passthrough, err := s.candidatesInWith(st, paneID, kinds, order, known)
	if err != nil || passthrough || len(pool) == 0 {
		return false, err
	}
	for _, a := range pool {
		if forwardsPaneLogin(a) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Service) candidatesIn(st routeState, paneID string) ([]Account, bool, error) {
	kinds, order, known := s.harnessOf(paneID)
	return s.candidatesInWith(st, paneID, kinds, order, known)
}

func (s *Service) candidatesInWith(st routeState, paneID string, kinds, order []string, known bool) ([]Account, bool, error) {
	passthrough := false
	pool := harnessPoolOf(kinds, order, known, st.accounts)
	if len(pool) == 0 {
		// Either no harness declaration to work from, or nothing configured
		// that it can use. Both mean the same thing to a pane: fall back to
		// the default account rather than fail.
		var err error
		if pool, passthrough, err = s.defaultPool(st, paneID); err != nil {
			return nil, false, err
		}
	}
	if head := overrideFor(st.accounts, st.paneRoutes[paneID]); head != nil {
		if head.ManualOnly || head.Kind == "openai" {
			// A session pinned to a manual-only or openai-compatible account
			// (OpenRouter, Z.ai, Ollama, etc.) must never silently fail over
			// onto Claude Max or another upstream that rejects its model IDs
			// or spends unrelated quota.
			pool = []Account{*head}
		} else {
			pool = headFirst(pool, *head)
		}
		passthrough = false // an override always names a configured account
	}
	// When the pass-through is the answer it is the WHOLE pool (defaultPool
	// returns it alone), so neither the dialect filter nor health ordering
	// can move it off the head.
	return s.health.order(sameDialect(pool)), passthrough, nil
}

// harnessPoolOf is tier 2: the accounts the pane's harness declared it can
// talk to, in its own order when it set one. nil when the pane has no
// recorded harness.
func harnessPoolOf(kinds, order []string, known bool, accs []Account) []Account {
	if !known {
		return nil
	}
	allowed := make([]Account, 0, len(accs))
	for _, a := range accs {
		if a.ManualOnly {
			continue
		}
		if KindAllowed(kinds, a.Kind) {
			allowed = append(allowed, a)
		}
	}
	return inOrder(subscriptionFirst(allowed, kinds), order)
}

// defaultPool is tier 3: the default account, then the other accounts of its
// own kind as failover. Same-kind is the only dialect-safe generalization
// available without a harness declaration to check, and it is exactly the
// shape the claude subscription pool has had since it shipped.
//
// The synthetic pass-through (no route configured) pools with nothing: it
// forwards the pane's OWN login, so failing it over onto a keyed account
// would silently change whose credential answers.
func (s *Service) defaultPool(st routeState, paneID string) ([]Account, bool, error) {
	route := st.global
	if name, ok := st.paneRoutes[paneID]; ok {
		route = name
	}
	// An empty route is the synthetic pass-through. Tested on the ROUTE and
	// not on the resolved name, which is "anthropic" and is a name a real
	// account may legally take — matching on it would pool a pane's own login
	// with keyed accounts, the one thing this branch exists to prevent.
	if route == "" {
		return []Account{{Name: "anthropic", Kind: "anthropic", BaseURL: s.defaultUpstream, ForwardsPaneLogin: true}}, true, nil
	}
	preferred := findAccount(st.accounts, route)
	if preferred == nil {
		// A route naming a deleted account fails LOUDLY rather than falling
		// back: guessing where to send a pane's tokens is worse than saying
		// the routing is broken.
		return nil, false, fmt.Errorf("llm route %q names no account", route)
	}
	pool := []Account{*preferred}
	if preferred.ManualOnly {
		return pool, false, nil
	}
	for _, a := range st.accounts {
		if a.ManualOnly {
			continue
		}
		if a.Kind == preferred.Kind && a.Name != preferred.Name {
			pool = append(pool, a)
		}
	}
	return pool, false, nil
}

func overrideFor(accs []Account, name string) *Account {
	if name == "" {
		return nil
	}
	return findAccount(accs, name)
}

// subscriptionFirst floats meridian accounts to the front for a harness that
// declared it can use one, keeping everything else in configured order.
//
// This is the ONE place a kind outranks the account order, and it is not a
// general kind priority: the account order is the visible rule and stays the
// rule. A meridian account is a sidecar that spends a Claude SUBSCRIPTION,
// and opencode and pi declare it precisely so they spend that rather than a
// metered key (harness.go's defaultAccountKinds says so). Ordering those two
// by the account list alone would move their spend from a subscription to an
// API key with nothing announcing it. The KIND order in that map is inert —
// KindAllowed is set membership — so this function is the whole effect, and
// BOTH lenses mirror it when they preview a harness's order.
//
// A per-harness account order still wins: inOrder runs after this, so a user
// who wants the key first says so and gets it.
func subscriptionFirst(allowed []Account, kinds []string) []Account {
	if !slices.Contains(kinds, KindMeridian) {
		return allowed
	}
	out := make([]Account, 0, len(allowed))
	for _, a := range allowed {
		if a.Kind == KindMeridian {
			out = append(out, a)
		}
	}
	for _, a := range allowed {
		if a.Kind != KindMeridian {
			out = append(out, a)
		}
	}
	return out
}

// inOrder sorts allowed accounts by a harness's declared order: the named
// ones first in that order, then everything else as configured. A name that
// no longer matches an account is skipped rather than failing the pane —
// account names rot as accounts are renamed and deleted, and a stale entry
// in a preference list is not a reason to stop answering.
func inOrder(allowed []Account, order []string) []Account {
	if len(order) == 0 {
		return allowed
	}
	out := make([]Account, 0, len(allowed))
	for _, name := range order {
		if a := findAccount(allowed, name); a != nil && findAccount(out, name) == nil {
			out = append(out, *a)
		}
	}
	for _, a := range allowed {
		if findAccount(out, a.Name) == nil {
			out = append(out, a)
		}
	}
	return out
}

// headFirst promotes one account to the front, keeping the rest in order.
func headFirst(pool []Account, head Account) []Account {
	out := []Account{head}
	for _, a := range pool {
		if a.Name != head.Name {
			out = append(out, a)
		}
	}
	return out
}

// sameDialect drops members that cannot serve the request the head's dialect
// will build. The kind checkboxes are advisory (an unknown harness may need
// an override the registry has never heard of); this is not.
func sameDialect(pool []Account) []Account {
	if len(pool) < 2 {
		return pool
	}
	want := dialectOf(pool[0].Kind)
	out := make([]Account, 0, len(pool))
	out = append(out, pool[0])
	for _, a := range pool[1:] {
		if dialectOf(a.Kind) == want {
			out = append(out, a)
		}
	}
	return out
}
