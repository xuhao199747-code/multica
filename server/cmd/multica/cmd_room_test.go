package main

import (
	"testing"

	"github.com/spf13/cobra"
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
	for _, want := range []string{"assign", "reply", "result", "history", "remember", "forget", "cancel", "task", "routine"} {
		if !subs[want] {
			t.Errorf("missing room subcommand %q", want)
		}
	}
	var routineCmd *cobra.Command
	for _, c := range roomCmd.Commands() {
		if c.Name() == "routine" {
			routineCmd = c
			break
		}
	}
	if routineCmd == nil {
		t.Fatal("room routine command missing")
	}
	routineSubs := map[string]bool{}
	for _, c := range routineCmd.Commands() {
		routineSubs[c.Name()] = true
	}
	for _, want := range []string{"list", "create", "update", "pause", "resume", "delete", "runs"} {
		if !routineSubs[want] {
			t.Errorf("missing room routine subcommand %q", want)
		}
	}
	historyCmd := roomCmd.Commands()[0]
	for _, c := range roomCmd.Commands() {
		if c.Name() == "history" {
			historyCmd = c
		}
	}
	for _, flag := range []string{"query", "from", "to", "sender", "task-id", "kind"} {
		if historyCmd.Flags().Lookup(flag) == nil {
			t.Errorf("room history missing flag %q", flag)
		}
	}
}

func TestRoomRoutineBodyFromFlags(t *testing.T) {
	cmd := &cobra.Command{Use: "create"}
	addRoutineFlags(cmd)
	_ = cmd.Flags().Parse([]string{
		"--name", "站会", "--instruction", "请汇报进展",
		"--schedule", "interval", "--interval", "300",
		"--timezone", "Asia/Shanghai", "--missed-policy", "catch_up",
		"--max-runs", "10", "--agents", "agent-a,agent-b",
	})
	body, err := routineBodyFromFlags(cmd, true)
	if err != nil {
		t.Fatalf("routineBodyFromFlags: %v", err)
	}
	if body["instruction"] != "请汇报进展" || body["schedule_type"] != "interval" ||
		body["interval_seconds"] != 300 || body["timezone"] != "Asia/Shanghai" ||
		body["missed_policy"] != "catch_up" || body["max_runs"] != 10 {
		t.Fatalf("unexpected body: %+v", body)
	}
	ids, ok := body["target_agent_ids"].([]string)
	if !ok || len(ids) != 2 || ids[0] != "agent-a" || ids[1] != "agent-b" {
		t.Fatalf("unexpected target_agent_ids: %#v", body["target_agent_ids"])
	}
	empty := &cobra.Command{Use: "create"}
	addRoutineFlags(empty)
	if _, err := routineBodyFromFlags(empty, true); err == nil {
		t.Fatal("expected error when instruction is missing")
	}
}
