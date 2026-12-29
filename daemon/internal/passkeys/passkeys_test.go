package passkeys

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/passkeys/passkeytest"
	"ccmux.dev/ccmuxd/internal/store"
)

const (
	pat  = "pat@example.com"
	dana = "dana@example.com"
	site = "ccmux.tail0.ts.net"
)

type rig struct {
	*Desk
	t     *testing.T
	st    *store.SQLite
	clock time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{t: t, st: st, clock: time.UnixMilli(1_800_000_000_000)}
	r.Desk = &Desk{Store: st, Site: func() Site { return HTTPS(site) }, Now: func() time.Time { return r.clock }}
	return r
}

func device(login string) *passkeytest.Device {
	d := passkeytest.New(site, "https://"+site)
	d.Handle = handle(login)
	return d
}

// want fails unless err is a Problem of that code; "" wants no error.
func (r *rig) want(what string, err error, code string) {
	r.t.Helper()
	var p *Problem
	switch {
	case code == "" && err != nil:
		r.t.Fatalf("%s: %v", what, err)
	case code != "" && (!errors.As(err, &p) || p.Code != code):
		r.t.Fatalf("%s: %v, want the code %q", what, err, code)
	}
}

func (r *rig) askRegister(login, grant string) string {
	r.t.Helper()
	out, err := r.StartRegister(login, grant)
	r.want("start to register", err, "")
	return out.Response.Challenge.String()
}

func (r *rig) register(login, grant string, d *passkeytest.Device) {
	r.t.Helper()
	_, err := r.FinishRegister(login, grant, "Mac", d.Create(r.askRegister(login, grant)))
	r.want("register", err, "")
}

func (r *rig) askUnlock(login string) string {
	r.t.Helper()
	out, err := r.StartUnlock(login)
	r.want("start to unlock", err, "")
	return out.Response.Challenge.String()
}

func (r *rig) unlock(login string, d *passkeytest.Device) Grant {
	r.t.Helper()
	g, err := r.FinishUnlock(login, "", d.Get(r.askUnlock(login)))
	r.want("unlock", err, "")
	return g
}

func TestATouchUnlocksForFiveMinutesAndNoLonger(t *testing.T) {
	r := newRig(t)
	if _, err := r.StartUnlock(pat); err == nil {
		t.Fatal("no passkey yet, and an unlock began")
	} else {
		r.want("no passkey yet", err, None)
	}
	mac := device(pat)
	r.register(pat, "", mac)
	g := r.unlock(pat, mac)
	if g.Label != "Mac" || len(g.Value) != 64 {
		t.Fatalf("grant = %+v", g)
	}
	if _, ok := r.Unlocked(dana, g.Value); ok {
		t.Error("another login's grant is taken")
	}
	if _, ok := r.Unlocked(pat, ""); ok {
		t.Error("no grant is taken")
	}
	r.clock = r.clock.Add(UnlockedFor - time.Millisecond)
	if _, ok := r.Unlocked(pat, g.Value); !ok {
		t.Error("the unlock ended early")
	}
	r.clock = r.clock.Add(time.Millisecond)
	if _, ok := r.Unlocked(pat, g.Value); ok {
		t.Error("using it made the unlock longer")
	}
	g = r.unlock(pat, mac)
	r.Lock(g.Value)
	if _, ok := r.Unlocked(pat, g.Value); ok {
		t.Error("it is open after Lock")
	}
	again := r.unlock(pat, mac)
	newer, err := r.FinishUnlock(pat, again.Value, mac.Get(r.askUnlock(pat)))
	r.want("a second touch", err, "")
	if _, ok := r.Unlocked(pat, again.Value); ok || newer.Value == again.Value {
		t.Error("the grant from before a new touch still opens")
	}
	if list, _ := r.List(pat); len(list) != 1 || list[0].LastUsedAt != r.clock.UnixMilli() || strings.Contains(string(list[0].Credential), "clientDataJSON\":\"") {
		t.Errorf("the row = %+v %s", list, list[0].Credential)
	}
}

// Each wrong answer differs from a right one in one thing, and the right
// one, made the same way, is taken.
func TestAWrongUnlockIsRefused(t *testing.T) {
	r := newRig(t)
	mac := device(pat)
	r.register(pat, "", mac)
	r.unlock(pat, mac)
	for what, spoil := range map[string]func(*passkeytest.Device){
		"another origin":       func(d *passkeytest.Device) { d.Origin = "https://ccmux.dev.example.com" },
		"http, not https":      func(d *passkeytest.Device) { d.Origin = "http://" + site },
		"another site's id":    func(d *passkeytest.Device) { d.SiteID = "dev.example.com" },
		"no user verification": func(d *passkeytest.Device) { d.NoVerify = true },
		"another person":       func(d *passkeytest.Device) { d.Handle = handle(dana) },
	} {
		d := *mac
		spoil(&d)
		_, err := r.FinishUnlock(pat, "", d.Get(r.askUnlock(pat)))
		r.want(what, err, Refused)
	}
	_, err := r.FinishUnlock(pat, "", device(pat).Get(r.askUnlock(pat)))
	r.want("a passkey nobody registered", err, Refused)
	r.unlock(pat, mac)
}

func TestAWrongRegistrationIsRefused(t *testing.T) {
	r := newRig(t)
	for what, spoil := range map[string]func(*passkeytest.Device){
		"another origin":       func(d *passkeytest.Device) { d.Origin = "https://ccmux.dev.example.com" },
		"another site's id":    func(d *passkeytest.Device) { d.SiteID = "dev.example.com" },
		"no user verification": func(d *passkeytest.Device) { d.NoVerify = true },
	} {
		d := device(pat)
		spoil(d)
		_, err := r.FinishRegister(pat, "", "Mac", d.Create(r.askRegister(pat, "")))
		r.want(what, err, Refused)
	}
	for _, label := range []string{" ", "a\nb", strings.Repeat("å", 41), "a‮b"} {
		_, err := r.FinishRegister(pat, "", label, nil)
		r.want("the name "+label, err, Invalid)
	}
	r.register(pat, "", device(pat))
}

// A challenge works once, for two minutes, for the person and the purpose it
// was made for, and a failed try uses it up.
func TestAChallengeWorksOnceForItsOwnPurpose(t *testing.T) {
	r := newRig(t)
	mac, phone := device(pat), device(dana)
	r.register(pat, "", mac)
	r.register(dana, "", phone)

	answer := mac.Get(r.askUnlock(pat))
	_, err := r.FinishUnlock(pat, "", answer)
	r.want("the first time", err, "")
	_, err = r.FinishUnlock(pat, "", answer)
	r.want("the same answer again", err, Refused)

	c := r.askUnlock(pat)
	bad := *mac
	bad.NoVerify = true
	_, err = r.FinishUnlock(pat, "", bad.Get(c))
	r.want("a failed try", err, Refused)
	_, err = r.FinishUnlock(pat, "", mac.Get(c))
	r.want("the challenge of a failed try", err, Refused)

	_, err = r.FinishUnlock(dana, "", phone.Get(r.askUnlock(pat)))
	r.want("another login's challenge", err, Refused)

	g := r.unlock(pat, mac)
	_, err = r.FinishUnlock(pat, "", mac.Get(r.askRegister(pat, g.Value)))
	r.want("a challenge to register, used to unlock", err, Refused)
	_, err = r.FinishRegister(pat, g.Value, "Phone", device(pat).Create(r.askUnlock(pat)))
	r.want("a challenge to unlock, used to register", err, Refused)

	c = r.askUnlock(pat)
	r.clock = r.clock.Add(AskedFor)
	_, err = r.FinishUnlock(pat, "", mac.Get(c))
	r.want("after two minutes", err, Refused)

	first := r.askUnlock(pat)
	for range asksKept {
		r.clock = r.clock.Add(time.Millisecond)
		c = r.askUnlock(pat)
	}
	_, err = r.FinishUnlock(pat, "", mac.Get(first))
	r.want("the oldest of too many", err, Refused)
	_, err = r.FinishUnlock(pat, "", mac.Get(c))
	r.want("the newest", err, "")
}

func TestOnlyTheFirstDeviceNeedsNoTouch(t *testing.T) {
	r := newRig(t)
	mac, phone, other := device(pat), device(pat), device(dana)
	// Two devices begin while there is none; the first to finish is the
	// first, and the other needs a touch on it after all.
	late := r.askRegister(pat, "")
	r.register(pat, "", mac)
	_, err := r.FinishRegister(pat, "", "Phone", phone.Create(late))
	r.want("began as the first, finished as the second", err, Locked)

	_, err = r.StartRegister(pat, "")
	r.want("a second device without a touch", err, Locked)
	r.register(dana, "", other)
	danas := r.unlock(dana, other)
	_, err = r.StartRegister(pat, danas.Value)
	r.want("with another login's unlock", err, Locked)
	_, err = r.Remove(pat, "", mac.ID())
	r.want("a removal without a touch", err, Locked)

	g := r.unlock(pat, mac)
	c := r.askRegister(pat, g.Value)
	r.clock = r.clock.Add(time.Minute)
	_, err = r.FinishRegister(pat, g.Value, "Phone", phone.Create(c))
	r.want("a second device with a touch", err, "")
	_, err = r.FinishRegister(pat, g.Value, "Phone", phone.Create(r.askRegister(pat, g.Value)))
	r.want("the same one twice", err, Taken)
	_, err = r.Remove(pat, g.Value, other.ID())
	r.want("another person's device", err, Missing)

	onPhone := r.unlock(pat, phone)
	if _, err := r.Remove(pat, g.Value, phone.ID()); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Unlocked(pat, onPhone.Value); ok {
		t.Error("an unlock made with a removed passkey still opens")
	}
	if _, ok := r.Unlocked(pat, g.Value); !ok {
		t.Error("removing one ended the unlock made with another")
	}
}

func TestResetTakesAPersonsPasskeysUnlocksAndChallenges(t *testing.T) {
	r := newRig(t)
	mac, other := device(pat), device(dana)
	r.register(pat, "", mac)
	r.register(dana, "", other)
	g, danas := r.unlock(pat, mac), r.unlock(dana, other)
	c := r.askUnlock(pat)
	if n, err := r.Reset(pat); n != 1 || err != nil {
		t.Fatalf("reset = %d, %v", n, err)
	}
	if _, ok := r.Unlocked(pat, g.Value); ok {
		t.Error("still unlocked after a reset")
	}
	_, err := r.FinishUnlock(pat, "", mac.Get(c))
	r.want("a challenge from before", err, Refused)
	if _, ok := r.Unlocked(dana, danas.Value); !ok {
		t.Error("another person was locked too")
	}
	_, err = r.Reset("")
	r.want("nobody's", err, Invalid)
	r.register(pat, "", mac)
}

// A device that counts its signatures and counts backwards may be a copy.
func TestACountThatGoesBackIsRefused(t *testing.T) {
	r := newRig(t)
	key := device(pat)
	key.Synced, key.Count = false, 5
	r.register(pat, "", key)
	key.Count = 6
	r.unlock(pat, key)
	_, err := r.FinishUnlock(pat, "", key.Get(r.askUnlock(pat)))
	r.want("the same count again", err, Refused)
	key.Count = 7
	r.unlock(pat, key)
}

func TestWithoutAnHTTPSNameThereIsNothing(t *testing.T) {
	r := newRig(t)
	r.Site = func() Site { return HTTPS("") }
	_, err := r.StartRegister(pat, "")
	r.want("no name", err, NoSite)
}

func TestGrantsAreHashedInMemory(t *testing.T) {
	r := newRig(t)
	mac := device(pat)
	r.register(pat, "", mac)

	g := r.unlock(pat, mac)
	if g.Value == "" {
		t.Fatal("FinishUnlock must return the raw cookie value once")
	}
	wantKey := grantKey(g.Value)
	if len(r.grants) != 1 {
		t.Fatalf("grants len = %d, want 1", len(r.grants))
	}
	stored, ok := r.grants[wantKey]
	if !ok {
		t.Fatal("grant is not stored under SHA-256 of cookie value")
	}
	if stored.Value != "" {
		t.Fatalf("stored grant must not keep raw cookie value, got %q", stored.Value)
	}
	got, ok := r.Unlocked(pat, g.Value)
	if !ok || got.Value != "" || got.Login != pat || got.Label != "Mac" {
		t.Fatalf("Unlocked = %+v, %v", got, ok)
	}

	// Re-unlocking replaces the hashed old grant and keeps no raw value.
	next, err := r.FinishUnlock(pat, g.Value, mac.Get(r.askUnlock(pat)))
	r.want("re-unlock", err, "")
	if _, ok := r.grants[wantKey]; ok {
		t.Fatal("old hashed grant was not removed on re-unlock")
	}
	if nextStored, ok := r.grants[grantKey(next.Value)]; !ok || nextStored.Value != "" {
		t.Fatalf("re-unlocked grant not hashed cleanly: %+v, %v", nextStored, ok)
	}

	// Lock deletes by hash.
	r.Lock(next.Value)
	if len(r.grants) != 0 {
		t.Fatalf("grants after Lock = %d, want 0", len(r.grants))
	}
}
