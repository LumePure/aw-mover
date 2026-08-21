package processcheck

import (
	"encoding/csv"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strings"
)

var watchedProcesses = map[string]struct{}{
	"claude": {}, "claude.exe": {},
	"codex": {}, "codex.exe": {},
	"kimi": {}, "kimi.exe": {}, "kimi-code": {}, "kimi-code.exe": {},
	// Grok Build can load Claude compatibility hooks and write shared agent
	// state, so it must be closed during a migration as well.
	"grok": {}, "grok.exe": {},
	"orca": {}, "orca.exe": {},
	"orca-terminal-daemon.exe": {},
	"cc-switch":                {}, "cc-switch.exe": {},
	"kimi-cu": {}, "kimi-cu.exe": {},
}

func EnsureAgentsStopped() error {
	running, err := RunningAgents()
	if err != nil {
		return fmt.Errorf("check running agent processes: %w", err)
	}
	if len(running) > 0 {
		return fmt.Errorf("close agent clients before apply/undo: %s", strings.Join(running, ", "))
	}
	return nil
}

func RunningAgents() ([]string, error) {
	var names []string
	if runtime.GOOS == "windows" {
		output, err := exec.Command("tasklist", "/fo", "csv", "/nh").Output()
		if err != nil {
			return nil, err
		}
		reader := csv.NewReader(strings.NewReader(string(output)))
		records, err := reader.ReadAll()
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			if len(record) > 0 {
				names = append(names, record[0])
			}
		}
	} else {
		output, err := exec.Command("ps", "-A", "-o", "comm=").Output()
		if err != nil {
			return nil, err
		}
		names = strings.Fields(string(output))
	}
	seen := map[string]struct{}{}
	for _, name := range names {
		base := strings.ToLower(strings.TrimSpace(name))
		if index := strings.LastIndexAny(base, `/\\`); index >= 0 {
			base = base[index+1:]
		}
		if _, watched := watchedProcesses[base]; watched {
			seen[base] = struct{}{}
		}
	}
	result := make([]string, 0, len(seen))
	for name := range seen {
		result = append(result, name)
	}
	sort.Strings(result)
	return result, nil
}
