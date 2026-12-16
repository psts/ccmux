package main

import (
	"errors"
	"slices"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
)

type storedValues struct {
	list []store.KeyValue
	err  error
}

func (s storedValues) KeyValues() ([]store.KeyValue, error) { return s.list, s.err }

func TestTheStoredKeysAreNeverWrittenIntoMemory(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("CCMUXD_ROOT", t.TempDir())
	got, err := memoryTidySecrets(storedValues{list: []store.KeyValue{{Name: "LONG", Value: "12345678"}, {Name: "SHORT", Value: "1234567"}}})
	if err != nil || !slices.Contains(got, "12345678") || slices.Contains(got, "1234567") {
		t.Fatalf("%d values, %v", len(got), err)
	}
	if _, err := memoryTidySecrets(storedValues{err: errors.New("locked")}); err == nil {
		t.Fatal("keys that cannot be read are an error, not none")
	}
}
