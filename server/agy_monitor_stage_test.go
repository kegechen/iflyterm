package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeTaskStageLineFiltersTerminalNoise(t *testing.T) {
	noiseCases := []struct {
		name string
		raw  string
	}{
		{"curl_zero_progress", "  0     0    0     0    0     0      0      0 --:--:--  0:00:45 --:--:--     0"},
		{"curl_zero_progress_compact", "0 0 0 0 0 0 0 0 --:--:-- 0:00:45 --:--:-- 0"},
		{"curl_nonzero_progress", "100 15.2M  100 15.2M    0     0  1234k      0  0:00:12  0:00:12 --:--:-- 1520k"},
		{"curl_mid_transfer", " 42 50.0M   42 21.0M    0     0   512k      0  0:01:39  0:00:41  0:00:58  612k"},
		{"curl_ansi_wrapped", "\x1b[2K\r  0     0    0     0    0     0      0      0 --:--:--  0:00:45 --:--:--     0"},
		{"curl_header_line1", "  % Total    % Received % Xferd  Average Speed   Time    Time     Time  Current"},
		{"curl_header_line2", "                                 Dload  Upload   Total   Spent    Left  Speed"},
		{"curl_hash_bar", "####"},
		{"curl_hash_bar_pct", "################ 42.3%"},
		{"wget_bracket_bar_pct", "[=====>    ] 52%"},
		{"wget_pct_bracket_bar", "50% [====>]"},
		{"wget_glued_bar_full", "50%[===================>                  ] 12,345,678  1.23MB/s  eta 10s"},
		{"wget_filename_bar_pct", "iFlyTerm-v1.2.1.apk  42%[=========>          ]  10.2M  1.2MB/s    eta 8s"},
		{"wget_dots_pct", ".... 10%"},
		{"wget_dot_meter_row", "   100K .......... .......... 20% 1.2M 3s"},
		{"tqdm_unicode_bar", " 50% |████████████▌            | 12.3M/24.6M [00:05<00:05, 2.4MB/s]"},
		{"single_rbracket", "]"},
		{"single_lbracket", "["},
		{"single_backslash", `\`},
		{"single_pipe", "|"},
		{"single_slash", "/"},
		{"single_dash", "-"},
		{"dots_only", "..."},
		{"equals_only", "==="},
		{"dashes_only", "---"},
		{"stars_only", "***"},
		{"braille_single_1", "⠋"},
		{"braille_single_2", "⠙"},
		{"braille_single_3", "⠹"},
		{"braille_single_4", "⠸"},
		{"braille_single_5", "⠼"},
		{"braille_single_6", "⠴"},
		{"braille_single_7", "⠦"},
		{"braille_single_8", "⠧"},
		{"braille_single_9", "⠇"},
		{"braille_single_10", "⠏"},
		{"braille_sequence", "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"},
		{"whitespace_only", "   \t  "},
		{"control_only", "\x1b[32m   \x1b[0m"},
		{"bare_percent", "52%"},
		{"powershell_profile", "Profile loaded in 1234ms (posh-git deferred)"},
		{"powershell_prompt", `PS C:\workspace\demo>`},
	}

	for _, tc := range noiseCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeTaskStageLine(tc.raw); got != "" {
				t.Fatalf("sanitizeTaskStageLine(%q) = %q, want empty string", tc.raw, got)
			}
		})
	}
}

func TestSanitizeTaskStageLinePreservesValidStatusLines(t *testing.T) {
	validCases := []struct {
		name string
		raw  string
		want string
	}{
		{"downloading_semver", "Downloading v1.2.1-beta...", "Downloading v1.2.1-beta..."},
		{"mirror_started", "Fast mirror download started", "Fast mirror download started"},
		{"step_sha256", "Step 2/5: verifying SHA-256", "Step 2/5: verifying SHA-256"},
		{"pass_ratio", "52/52 PASS", "52/52 PASS"},
		{"chinese_done", "构建完成", "构建完成"},
		{"chinese_fetch", "拉取产物中", "拉取产物中"},
		{"short_ok", "OK", "OK"},
		{"short_pass", "PASS", "PASS"},
		{"http_200_ok", "200 OK", "200 OK"},
		{"downloaded_summary", "Downloaded 15.2M in 3s", "Downloaded 15.2M in 3s"},
		{"ansi_valid", "\x1b[32mStep 2/5: verifying SHA-256\x1b[0m", "Step 2/5: verifying SHA-256"},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeTaskStageLine(tc.raw); got != tc.want {
				t.Fatalf("sanitizeTaskStageLine(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestInferBgTaskKindAndStageBacktracksPastCurlNoise(t *testing.T) {
	logTail := strings.Join([]string{
		"Profile loaded in 900ms",
		"Fast mirror download started",
		"Downloading v1.2.1-beta...",
		"  % Total    % Received % Xferd  Average Speed   Time    Time     Time  Current",
		"                                 Dload  Upload   Total   Spent    Left  Speed",
		"  0     0    0     0    0     0      0      0 --:--:--  0:00:01 --:--:--     0\r" +
			"  0     0    0     0    0     0      0      0 --:--:--  0:00:45 --:--:--     0\r" +
			"100 15.2M  100 15.2M    0     0  1234k      0  0:00:12  0:00:12 --:--:-- 1520k",
		"[=====>    ] 52%",
		"100K .......... .......... 20% 1.2M 3s",
		"⠋",
		"]",
	}, "\n")

	kind, stage := inferBgTaskKindAndStage("shell", logTail)
	if kind != "shell" {
		t.Fatalf("expected kind=shell, got %q", kind)
	}
	if stage != "Downloading v1.2.1-beta..." {
		t.Fatalf("expected stage to backtrack to meaningful line, got %q", stage)
	}
}

func TestInferBgTaskKindAndStageAllNoiseReturnsEmpty(t *testing.T) {
	allNoise := strings.Join([]string{
		"Profile loaded in 1020ms",
		"  % Total    % Received % Xferd  Average Speed   Time    Time     Time  Current",
		"                                 Dload  Upload   Total   Spent    Left  Speed",
		"  0     0    0     0    0     0      0      0 --:--:--  0:00:45 --:--:--     0",
		"####",
		"[=====>    ] 52%",
		".... 10%",
		"|",
		"/",
		"-",
		`\`,
		"⠋",
		"]",
	}, "\n")

	kind, stage := inferBgTaskKindAndStage("shell", allNoise)
	if kind != "shell" {
		t.Fatalf("expected kind=shell, got %q", kind)
	}
	if stage != "" {
		t.Fatalf("expected empty stage for all-noise log, got %q", stage)
	}
}

func TestInferBgTaskKindAndStagePreservesBuildToolClassifiers(t *testing.T) {
	cases := []struct {
		name      string
		curKind   string
		logTail   string
		wantKind  string
		wantStage string
	}{
		{
			name:      "winbuild_queued_pos",
			curKind:   "shell",
			logTail:   "WINBUILD_EVENT:QUEUED pos=2\n  0     0    0     0    0     0      0      0 --:--:--  0:00:45 --:--:--     0",
			wantKind:  "winbuild",
			wantStage: "排队中 #2",
		},
		{
			name:      "winbuild_started",
			curKind:   "winbuild",
			logTail:   "[winbuild-agent] running go test ./...",
			wantKind:  "winbuild",
			wantStage: "远端编译中",
		},
		{
			name:      "rbuild_fetching",
			curKind:   "shell",
			logTail:   "RBUILD_EVENT:FETCHING artifact.apk",
			wantKind:  "rbuild",
			wantStage: "拉取产物中",
		},
		{
			name:      "build_tea_building",
			curKind:   "shell",
			logTail:   "[build_tea] 正在打包 Android release",
			wantKind:  "build_tea",
			wantStage: "云端构建中",
		},
		{
			name:      "devops_queued",
			curKind:   "shell",
			logTail:   "[devops-build] pipeline status: queued",
			wantKind:  "devops",
			wantStage: "云端排队中",
		},
		{
			name:      "workflow_empty_log",
			curKind:   "workflow",
			logTail:   "",
			wantKind:  "workflow",
			wantStage: "执行工作流中",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotKind, gotStage := inferBgTaskKindAndStage(tc.curKind, tc.logTail)
			if gotKind != tc.wantKind || gotStage != tc.wantStage {
				t.Fatalf("inferBgTaskKindAndStage(%q, ...) = (%q, %q), want (%q, %q)",
					tc.curKind, gotKind, gotStage, tc.wantKind, tc.wantStage)
			}
		})
	}
}

func TestResolveCachedTaskLogStageTailBoundaries(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", tmp)

	convID := "77777777-7777-4777-8777-777777777777"
	taskDir := filepath.Join(tmp, "brain", convID, ".system_generated", "tasks")
	if err := os.MkdirAll(taskDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 1) >16KB of CR-only curl progress frames must not leak a truncated mid-line fragment.
	crOnlyPath := filepath.Join(taskDir, "task-cr-only.log")
	curlFrame := "\r  0     0    0     0    0     0      0      0 --:--:--  0:00:45 --:--:--     0"
	crOnlyBody := strings.Repeat(curlFrame, 300) // ~24KB > 16KB
	if err := os.WriteFile(crOnlyPath, []byte(crOnlyBody), 0644); err != nil {
		t.Fatal(err)
	}
	fi1, err := os.Stat(crOnlyPath)
	if err != nil {
		t.Fatal(err)
	}
	kind1, stage1 := resolveCachedTaskLogStage(crOnlyPath, fi1.Size(), fi1.ModTime().UnixNano(), "shell")
	if kind1 != "shell" || stage1 != "" {
		t.Fatalf("CR-only >16KB curl log expected (shell, \"\"), got (%q, %q)", kind1, stage1)
	}

	// 2) Meaningful line followed by ~6KB of curl progress frames is still recovered within 16KB tail.
	backtrackPath := filepath.Join(taskDir, "task-backtrack.log")
	backtrackBody := "Step 2/5: verifying SHA-256\n" + strings.Repeat(curlFrame, 80) // ~6.4KB
	if err := os.WriteFile(backtrackPath, []byte(backtrackBody), 0644); err != nil {
		t.Fatal(err)
	}
	fi2, err := os.Stat(backtrackPath)
	if err != nil {
		t.Fatal(err)
	}
	kind2, stage2 := resolveCachedTaskLogStage(backtrackPath, fi2.Size(), fi2.ModTime().UnixNano(), "shell")
	if kind2 != "shell" || stage2 != "Step 2/5: verifying SHA-256" {
		t.Fatalf("expected backtrack recovery through 6KB curl tail, got (%q, %q)", kind2, stage2)
	}
}
