package execenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInternalDutyWriteContextFilesIsolatesPromptAndTools(t *testing.T) {
	workDir := t.TempDir()
	ctx := TaskContextForEnv{
		InternalDuty:      true,
		AgentID:           "agent-1",
		AgentName:         "普通研发",
		AgentInstructions: "普通人设：写代码、改文件、发群消息",
		AgentSkills: []SkillContextForEnv{{
			ID:      "s1",
			Name:    "normal-skill",
			Content: "普通技能正文",
		}},
		WorkspaceContext: "无关 workspace 指令",
		ProjectID:        "p1",
		ProjectResources: []ProjectResourceForEnv{{ID: "r1", ResourceType: "github_repo"}},
	}

	prepared, err := writeContextFilesTracked(workDir, "opencode", ctx, &sidecarManifest{}, map[string]string{})
	if err != nil {
		t.Fatalf("writeContextFilesTracked: %v", err)
	}
	if len(prepared) != 0 {
		t.Fatalf("internal duty prepared skills = %v, want none", prepared)
	}
	if _, err := os.Stat(filepath.Join(workDir, "opencode.json")); err != nil {
		t.Fatalf("opencode.json not written: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(workDir, "opencode.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"*":"deny"`, `"bash":"deny"`, `"edit":"deny"`, `"write":"deny"`, `"webfetch":"deny"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("opencode duty config missing %s: %s", want, raw)
		}
	}
	if _, err := os.Stat(filepath.Join(workDir, ".opencode", "skills")); !os.IsNotExist(err) {
		t.Fatalf("internal duty task must not materialize skills dir: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(workDir, ".multica", "project", "resources.json")); !os.IsNotExist(err) {
		t.Fatalf("internal duty task must not materialize project resources: err=%v", err)
	}

	brief, err := InjectRuntimeConfig(workDir, "claude", ctx)
	if err != nil {
		t.Fatalf("InjectRuntimeConfig: %v", err)
	}
	for _, want := range []string{"Hidden Duty Agent", "Do not use tools"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("fixed duty brief missing %q:\n%s", want, brief)
		}
	}
	for _, forbidden := range []string{"普通人设", "普通技能正文", "无关 workspace 指令", "multica room assign", "Available Commands"} {
		if strings.Contains(brief, forbidden) {
			t.Fatalf("fixed duty brief leaked %q:\n%s", forbidden, brief)
		}
	}
	claudeBrief, err := os.ReadFile(filepath.Join(workDir, "CLAUDE.md"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(claudeBrief), "普通人设") || !strings.Contains(string(claudeBrief), "Hidden Duty Agent") {
		t.Fatalf("CLAUDE.md was not isolated to fixed duty brief:\n%s", claudeBrief)
	}
}
