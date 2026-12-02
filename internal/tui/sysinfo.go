package tui

import (
	"context"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

type systemStatus struct {
	ramUsedBytes  uint64
	ramTotalBytes uint64
	ramPercent    float64
	hasRAM        bool

	batPercent  int
	batCharging bool
	hasBattery  bool

	gitBranch    string
	gitStaged    int
	gitModified  int
	gitUntracked int
	hasGit       bool
}

type sysStatusMsg struct {
	status systemStatus
}

func (m *Model) refreshSystemStatusCmd() tea.Cmd {
	root := m.workspaceRoot
	return func() tea.Msg {
		return sysStatusMsg{status: collectSystemStatus(root)}
	}
}

func collectSystemStatus(workspaceRoot string) systemStatus {
	var st systemStatus
	if used, total, pct, ok := readRAMInfo(); ok {
		st.ramUsedBytes = used
		st.ramTotalBytes = total
		st.ramPercent = pct
		st.hasRAM = true
	}
	if pct, charging, ok := readBatteryInfo(); ok {
		st.batPercent = pct
		st.batCharging = charging
		st.hasBattery = true
	}
	if branch, staged, modified, untracked, ok := readGitStatus(workspaceRoot); ok {
		st.gitBranch = branch
		st.gitStaged = staged
		st.gitModified = modified
		st.gitUntracked = untracked
		st.hasGit = true
	}
	return st
}

func readGitStatus(root string) (branch string, staged, modified, untracked int, ok bool) {
	if strings.TrimSpace(root) == "" {
		return "", 0, 0, 0, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain=v1", "-b")
	out, err := cmd.Output()
	if err != nil {
		return "", 0, 0, 0, false
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	for i, line := range lines {
		if i == 0 && strings.HasPrefix(line, "## ") {
			head := strings.TrimPrefix(line, "## ")
			if b, _, found := strings.Cut(head, "..."); found {
				head = b
			} else if b, _, found := strings.Cut(head, " "); found {
				head = b
			}
			branch = strings.TrimSpace(head)
			branch = strings.TrimPrefix(branch, "No commits yet on ")
			continue
		}
		if len(line) < 2 {
			continue
		}
		x, y := line[0], line[1]
		if x == '?' && y == '?' {
			untracked++
			continue
		}
		if x != ' ' {
			staged++
		}
		if y != ' ' {
			modified++
		}
	}
	if branch == "" {
		branch = "HEAD"
	}
	return branch, staged, modified, untracked, true
}
