package daemon

import "strings"

// isInternalDutyTask reports whether this run is a hidden group-chat duty task
// (route / memory_review / room_summary). Such runs are strictly isolated:
// fixed prompt only, no persona/skills/MCP, and no tools.
func isInternalDutyTask(task Task) bool {
	return task.ChatRoom != nil && strings.TrimSpace(task.ChatRoom.InternalKind) != ""
}

func supportsInternalDutyProvider(provider string) bool {
	switch provider {
	case "opencode", "claude", "codex":
		return true
	default:
		return false
	}
}

// sanitizeInternalDutyTask strips every ordinary agent/profile integration from
// a hidden duty task before any environment preparation or provider launch.
// The server already omits these on claim; this is the daemon-side hard boundary
// so an older/malicious server payload cannot reintroduce them.
func sanitizeInternalDutyTask(task Task) Task {
	task.ConnectedApps = nil
	task.AppsGatewayToken = ""
	task.PluginHookTools = nil
	task.RemoteMCPConnections = nil
	task.RemoteMCPDaemonToken = ""
	task.WorkspaceContext = ""
	task.Repos = nil
	task.ProjectID = ""
	task.ProjectTitle = ""
	task.ProjectDescription = ""
	task.ProjectArchived = false
	task.ProjectResources = nil
	task.IssueID = ""
	task.TriggerCommentID = ""
	task.CoalescedCommentIDs = nil
	task.CoalescedComments = nil
	task.HandoffNote = ""
	task.InitiatorType = ""
	task.InitiatorID = ""
	task.InitiatorName = ""
	task.InitiatorEmail = ""
	task.RuntimeOwnerID = ""
	task.AccountableUserID = ""
	task.GitHubBotName = ""
	task.GitHubBotEmail = ""
	task.AgentGitIdentityMode = ""
	task.RequestingUserName = ""
	task.RequestingUserProfileDescription = ""
	task.IsLeaderTask = false
	task.SquadID = ""
	task.SquadName = ""
	task.PriorSessionID = ""
	task.PriorWorkDir = ""
	task.PriorSessionResumeUnavailable = true
	task.ModelOverride = ""
	if task.Agent != nil {
		agent := *task.Agent
		agent.Instructions = ""
		agent.Skills = nil
		agent.SkillRefs = nil
		agent.CustomEnv = nil
		agent.CustomArgs = nil
		agent.McpConfig = nil
		agent.DisabledRuntimeSkills = nil
		agent.RuntimeConfig = nil
		task.Agent = &agent
	}
	return task
}
