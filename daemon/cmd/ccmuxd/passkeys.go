package main

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

// cmdPasskeys removes a person's passkeys for the Keys page, for a device
// that was lost: their next passkey then needs no touch on an old one. It
// goes through the daemon, which ends their unlocks too and tells every
// subscribed device. A session outside the sandbox's walls can run it: the
// push is what makes that seen.
func cmdPasskeys(args []string) error {
	if len(args) != 2 || args[0] != "reset" {
		return errors.New("usage: ccmuxd passkeys reset LOGIN (their tailnet login, like pat@example.com)")
	}
	removed, err := resetPasskeys(&http.Client{Timeout: 10 * time.Second}, args[1])
	if err != nil {
		return err
	}
	if removed == 0 {
		return fmt.Errorf("%s has no passkeys here; a login is written as the tailnet has it", args[1])
	}
	fmt.Printf("removed %d of %s's passkeys; they can register a new one on the Keys page\n", removed, args[1])
	return nil
}

func resetPasskeys(client *http.Client, login string) (int, error) {
	var out struct{ Removed int }
	_, err := askDaemon(client, "/v1/passkeys/reset", map[string]string{"login": login}, &out)
	return out.Removed, err
}
