package passkeys

// The two ceremonies, as go-webauthn does them. It checks the type of an
// answer (create or get), its challenge, the page's origin, the site's id,
// that the person was verified and the signature.

import (
	"encoding/json"
	"errors"
	"log"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"ccmux.dev/ccmuxd/internal/store"
)

type session = webauthn.SessionData

// person is a login with its passkeys, as the library wants a user.
type person struct {
	login string
	creds []webauthn.Credential
}

func (p person) WebAuthnID() []byte                         { return handle(p.login) }
func (p person) WebAuthnName() string                       { return p.login }
func (p person) WebAuthnDisplayName() string                { return p.login }
func (p person) WebAuthnCredentials() []webauthn.Credential { return p.creds }

func personOf(login string, have []store.Passkey) (person, error) {
	p := person{login: login}
	for _, k := range have {
		var c webauthn.Credential
		if err := json.Unmarshal(k.Credential, &c); err != nil {
			return p, errors.New("the passkey " + k.Label + " cannot be read: " + err.Error())
		}
		p.creds = append(p.creds, c)
	}
	return p, nil
}

// kept is a credential as it is saved: without what its maker said about
// itself, which is asked for nowhere.
func kept(c *webauthn.Credential) ([]byte, error) {
	slim := *c
	slim.Attestation = webauthn.CredentialAttestation{}
	return json.Marshal(slim)
}

// relyingParty is the library set to the daemon's own address. A touch or a
// face is required, not a mere press.
func (d *Desk) relyingParty() (*webauthn.WebAuthn, error) {
	site := d.Site()
	if site.ID == "" {
		return nil, problem(NoSite, "this daemon has no https address on the tailnet, which passkeys need")
	}
	limit := webauthn.TimeoutConfig{Timeout: AskedFor, TimeoutUVD: AskedFor}
	return webauthn.New(&webauthn.Config{
		RPID: site.ID, RPDisplayName: "ccmux", RPOrigins: []string{site.Origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			UserVerification: protocol.VerificationRequired, ResidentKey: protocol.ResidentKeyRequirementPreferred,
		},
		Timeouts: webauthn.TimeoutsConfig{Login: limit, Registration: limit},
	})
}

func (d *Desk) beginRegister(login string, have []store.Passkey) (*protocol.CredentialCreation, session, error) {
	rp, err := d.relyingParty()
	if err != nil {
		return nil, session{}, err
	}
	who, err := personOf(login, have)
	if err != nil {
		return nil, session{}, err
	}
	// The device's own passkeys, so that it says it has one instead of
	// making a second.
	var mine []protocol.CredentialDescriptor
	for _, c := range who.creds {
		mine = append(mine, c.Descriptor())
	}
	out, sess, err := rp.BeginRegistration(who, webauthn.WithExclusions(mine))
	if err != nil {
		return nil, session{}, err
	}
	return out, *sess, nil
}

func (d *Desk) finishRegister(login string, response []byte) (*webauthn.Credential, error) {
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return nil, notAccepted(login, toRegister, err)
	}
	a, err := d.takeAsk(login, toRegister, parsed.Response.CollectedClientData.Challenge)
	if err != nil {
		return nil, err
	}
	rp, err := d.relyingParty()
	if err != nil {
		return nil, err
	}
	cred, err := rp.CreateCredential(person{login: login}, a.session, parsed)
	if err != nil {
		return nil, notAccepted(login, toRegister, err)
	}
	return cred, nil
}

func (d *Desk) beginUnlock(login string, have []store.Passkey) (*protocol.CredentialAssertion, session, error) {
	rp, err := d.relyingParty()
	if err != nil {
		return nil, session{}, err
	}
	who, err := personOf(login, have)
	if err != nil {
		return nil, session{}, err
	}
	out, sess, err := rp.BeginLogin(who)
	if err != nil {
		return nil, session{}, err
	}
	return out, *sess, nil
}

// finishUnlock is the passkey an answer proves, with its new sign count.
func (d *Desk) finishUnlock(login string, response []byte) (store.Passkey, error) {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return store.Passkey{}, notAccepted(login, toUnlock, err)
	}
	a, err := d.takeAsk(login, toUnlock, parsed.Response.CollectedClientData.Challenge)
	if err != nil {
		return store.Passkey{}, err
	}
	rp, err := d.relyingParty()
	if err != nil {
		return store.Passkey{}, err
	}
	have, err := d.Store.Passkeys(login)
	if err != nil {
		return store.Passkey{}, err
	}
	who, err := personOf(login, have)
	if err != nil {
		return store.Passkey{}, err
	}
	cred, err := rp.ValidateLogin(who, a.session, parsed)
	if err != nil {
		return store.Passkey{}, notAccepted(login, toUnlock, err)
	}
	if cred.Authenticator.CloneWarning {
		return store.Passkey{}, notAccepted(login, toUnlock, errors.New("its sign count went back, so there may be a copy of it"))
	}
	return withCredential(have, cred)
}

// withCredential is the row of a credential, holding it as it is now.
func withCredential(have []store.Passkey, cred *webauthn.Credential) (store.Passkey, error) {
	for _, p := range have {
		if p.ID == credentialID(cred.ID) {
			var err error
			p.Credential, err = kept(cred)
			return p, err
		}
	}
	return store.Passkey{}, problem(Missing, "that passkey is gone")
}

// notAccepted is the one thing a page is told of an answer that does not
// hold; why is for the daemon's log.
func notAccepted(login, purpose string, why error) error {
	detail := why.Error()
	var e *protocol.Error
	if errors.As(why, &e) && e.DevInfo != "" {
		detail += ": " + e.DevInfo
	}
	log.Printf("passkeys: an answer from %s to %s was refused: %q", login, purpose, detail)
	return problem(Refused, "that passkey was not accepted: try again")
}
