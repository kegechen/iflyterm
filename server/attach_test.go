package main

import (
	"os"
	"strconv"
	"testing"
)

func TestIsAttachSubcommandArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		cmdLine string
		want    bool
	}{
		{
			name: "args attach no target",
			args: []string{`C:\bin\iflyterm.exe`, "attach"},
			want: true,
		},
		{
			name: "args attach with flags and pid",
			args: []string{"wt-mirror.exe", "attach", "--sync-size", "23296"},
			want: true,
		},
		{
			name: "args short alias a",
			args: []string{"/usr/local/bin/iflyterm", "a", "12345"},
			want: true,
		},
		{
			name:    "cmdline fallback quoted path with spaces",
			cmdLine: `"C:\Program Files\iFlyTerm\iflyterm.exe" attach 23296`,
			want:    true,
		},
		{
			name: "mcp helper is not attach",
			args: []string{`C:\bin\wt-mirror.exe`, "mcp"},
			want: false,
		},
		{
			name: "web daemon is not attach",
			args: []string{`C:\bin\iflyterm.exe`, "web", "--no-auth"},
			want: false,
		},
		{
			name: "peer send mentioning attach is not attach",
			args: []string{`C:\bin\iflyterm.exe`, "peer", "send", "23296", "attach"},
			want: false,
		},
		{
			name:    "cmdline fallback run is not attach",
			cmdLine: `"C:\bin\wt-mirror.exe" run -- pwsh.exe`,
			want:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAttachSubcommandArgs(tc.args, tc.cmdLine); got != tc.want {
				t.Fatalf("isAttachSubcommandArgs(%q, %q) = %v, want %v", tc.args, tc.cmdLine, got, tc.want)
			}
		})
	}
}

func TestFilterAttachViewerSessionsWithProcs(t *testing.T) {
	sessions := []liveSession{
		// 23296: real agy session with child wt-mirror mcp (must be kept).
		{Info: SessionInfo{PID: 23296, Title: "Debug file upload"}},
		// 23352: outer wt-mirror run -> pwsh -> iflyterm attach (must be hidden).
		{Info: SessionInfo{PID: 23352, Title: "Debug file upload"}},
		// 33432: normal bare shell with no attach (must be kept).
		{Info: SessionInfo{PID: 33432, Title: "pwsh.exe"}},
		// 44000: live agent session that somehow also spawned an attach child (agent wins -> kept).
		{Info: SessionInfo{PID: 44000, Title: "Agent tab"}},
	}

	procs := map[uint32]procEntry{
		23296: {PID: 23296, PPID: 1, Name: "wt-mirror.exe"},
		19236: {PID: 19236, PPID: 23296, Name: "pwsh.exe"},
		34436: {PID: 34436, PPID: 19236, Name: "node.exe"},
		16700: {PID: 16700, PPID: 34436, Name: "agy.exe"},
		28860: {PID: 28860, PPID: 16700, Name: "wt-mirror.exe"}, // mcp child

		23352: {PID: 23352, PPID: 1, Name: "wt-mirror.exe"},
		17452: {PID: 17452, PPID: 23352, Name: "pwsh.exe"},
		28336: {PID: 28336, PPID: 17452, Name: "iflyterm.exe"}, // attach child

		33432: {PID: 33432, PPID: 1, Name: "wt-mirror.exe"},
		9764:  {PID: 9764, PPID: 33432, Name: "pwsh.exe"},

		44000: {PID: 44000, PPID: 1, Name: "wt-mirror.exe"},
		44001: {PID: 44001, PPID: 44000, Name: "pwsh.exe"},
		44002: {PID: 44002, PPID: 44001, Name: "claude.exe"},
		44003: {PID: 44003, PPID: 44001, Name: "iflyterm.exe"}, // hypothetical attach
	}

	attachPIDs := map[uint32]bool{
		28336: true,
		44003: true,
	}

	got := filterAttachViewerSessionsWithProcs(sessions, procs, func(pid uint32) bool {
		return attachPIDs[pid]
	})

	if len(got) != 3 {
		t.Fatalf("expected 3 visible sessions, got %d: %+v", len(got), got)
	}
	wantPIDs := []uint32{23296, 33432, 44000}
	for i, wp := range wantPIDs {
		if got[i].Info.PID != wp {
			t.Fatalf("got[%d].PID = %d, want %d", i, got[i].Info.PID, wp)
		}
	}
}

func TestDetectAndFilterSelfSessionForAttach(t *testing.T) {
	sessions := []liveSession{
		{Info: SessionInfo{PID: 23296}},
		{Info: SessionInfo{PID: 23352}},
	}
	t.Setenv("IFLYTERM_WT_PID", strconv.Itoa(23352))
	self := detectCurrentHostingWTPID(sessions, nil)
	if self != 23352 {
		t.Fatalf("detectCurrentHostingWTPID = %d, want 23352", self)
	}
	filtered := filterSelfSessionForAttach(sessions, self)
	if len(filtered) != 1 || filtered[0].Info.PID != 23296 {
		t.Fatalf("expected only PID 23296 after self filter, got %+v", filtered)
	}

	// Ancestor process tree fallback when IFLYTERM_WT_PID is empty (e.g. stripped env).
	t.Setenv("IFLYTERM_WT_PID", "")
	curPID := uint32(os.Getpid())
	procs := map[uint32]procEntry{
		23352:  {PID: 23352, PPID: 1, Name: "wt-mirror.exe"},
		17452:  {PID: 17452, PPID: 23352, Name: "pwsh.exe"},
		curPID: {PID: curPID, PPID: 17452, Name: "iflyterm.exe"},
	}
	if got := detectCurrentHostingWTPID(sessions, procs); got != 23352 {
		t.Fatalf("ancestor fallback detectCurrentHostingWTPID = %d, want 23352", got)
	}
	// Verify rawSessions still allows self-detection even when filterAttachViewerSessionsWithProcs hides 23352.
	afterViewerFilter := filterAttachViewerSessionsWithProcs(sessions, procs, func(pid uint32) bool {
		return pid == curPID
	})
	if len(afterViewerFilter) != 1 || afterViewerFilter[0].Info.PID != 23296 {
		t.Fatalf("expected attach viewer filter to hide 23352, got %+v", afterViewerFilter)
	}
}
