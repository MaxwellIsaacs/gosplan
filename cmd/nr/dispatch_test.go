package main

import (
	"reflect"
	"sort"
	"testing"
)

func TestDispatchCommandSet(t *testing.T) {
	var got []string
	for name := range commands {
		got = append(got, name)
	}
	sort.Strings(got)
	want := []string{"attest", "keygen", "replay", "run", "status", "verify", "verify-attestation", "version"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}
}

func TestDispatchUnknownCommand(t *testing.T) {
	if code := dispatch([]string{"bogus"}); code != exitError {
		t.Fatalf("dispatch(bogus) = %d, want %d", code, exitError)
	}
	if code := dispatch(nil); code != exitError {
		t.Fatalf("dispatch(nil) = %d, want %d", code, exitError)
	}
}

func TestDispatchVersion(t *testing.T) {
	if code := dispatch([]string{"version"}); code != exitPass {
		t.Fatalf("dispatch(version) = %d, want %d", code, exitPass)
	}
}
