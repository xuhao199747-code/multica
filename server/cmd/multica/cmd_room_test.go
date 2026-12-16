package main

import (
	"testing"
)

func TestRoomCommandRegistered(t *testing.T) {
	found := false
	for _, c := range rootCmd.Commands() {
		if c.Name() == "room" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("multica room command is not registered")
	}
	subs := map[string]bool{}
	for _, c := range roomCmd.Commands() {
		subs[c.Name()] = true
	}
	for _, want := range []string{"assign", "reply", "result", "history", "remember", "forget", "cancel", "task"} {
		if !subs[want] {
			t.Errorf("missing room subcommand %q", want)
		}
	}
}
