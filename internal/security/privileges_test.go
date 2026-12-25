package security

import (
	"reflect"
	"testing"
)

func TestDetectPrivileges(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cmd  string
		want []string
	}{
		{
			name: "empty command",
			cmd:  "",
			want: nil,
		},
		{
			name: "benign command without elevation",
			cmd:  "brew upgrade && echo done",
			want: nil,
		},
		{
			name: "sudo command",
			cmd:  "sudo apt install -y pkg",
			want: []string{"sudo"},
		},
		{
			name: "doas command",
			cmd:  "doas pacman -Syu",
			want: []string{"doas"},
		},
		{
			name: "pkexec command",
			cmd:  "pkexec dnf upgrade",
			want: []string{"pkexec"},
		},
		{
			name: "su exact match",
			cmd:  "su",
			want: []string{"su"},
		},
		{
			name: "su prefix with space",
			cmd:  "su - root -c whoami",
			want: []string{"su"},
		},
		{
			name: "su suffix with space",
			cmd:  "echo password | su",
			want: []string{"su"},
		},
		{
			name: "su middle with spaces",
			cmd:  "env VAR=1 su -c 'id'",
			want: []string{"su"},
		},
		{
			name: "su substring in benign words is ignored",
			cmd:  "supertool --version && submit-job && issue-tracker && visual-studio",
			want: nil,
		},
		{
			name: "pseudocode is not sudo",
			cmd:  "pseudocode --check",
			want: nil,
		},
		{
			name: "consudo is not sudo",
			cmd:  "consudo something",
			want: nil,
		},
		{
			name: "sysadmin is not admin",
			cmd:  "pip install sysadmin",
			want: nil,
		},
		{
			name: "supertool submit-job is not su",
			cmd:  "supertool submit-job",
			want: nil,
		},
		{
			name: "pkexecution is not pkexec",
			cmd:  "pkexecution something",
			want: nil,
		},
		{
			name: "prunas is not runas",
			cmd:  "prunas tool",
			want: nil,
		},
		{
			name: "windows runas without admin",
			cmd:  "runas /user:Alice cmd.exe",
			want: []string{"runas"},
		},
		{
			name: "windows runas with administrator",
			cmd:  "runas /user:Administrator cmd.exe",
			want: []string{"runas", "admin"},
		},
		{
			name: "windows runas token alone",
			cmd:  "powershell Start-Process cmd -Verb runAs",
			want: []string{"runas"},
		},
		{
			name: "windows admin token",
			cmd:  "powershell Start-Process cmd -Verb runAsAdministrator",
			want: []string{"runas", "admin"},
		},
		{
			name: "windows admin alone",
			cmd:  "open-admin-console",
			want: []string{"admin"},
		},
		{
			name: "case insensitive detection",
			cmd:  "SUDO DOAS PkExec RunAs ADMIN",
			want: []string{"sudo", "doas", "pkexec", "runas", "admin"},
		},
		{
			name: "deduplication of tokens",
			cmd:  "sudo apt update && sudo apt upgrade",
			want: []string{"sudo"},
		},
		{
			name: "multiple unix privilege tokens",
			cmd:  "sudo pkexec doas su - root",
			want: []string{"sudo", "doas", "pkexec", "su"},
		},
		{
			name: "windows gsudo privilege token",
			cmd:  "gsudo winget upgrade winget",
			want: []string{"gsudo"},
		},
		{
			name: "hyphenated foo-su is not su",
			cmd:  "foo-su --version",
			want: nil,
		},
		{
			name: "hyphenated su-helper is not su",
			cmd:  "su-helper --check",
			want: nil,
		},
		{
			name: "su as argument is not su",
			cmd:  "echo su",
			want: nil,
		},
		{
			name: "path-qualified su in command position",
			cmd:  "/bin/su -c id",
			want: []string{"su"},
		},
		{
			name: "admin in URL host is not admin",
			cmd:  "curl https://admin.example.com/install.sh",
			want: nil,
		},
		{
			name: "admin in URL path is not admin",
			cmd:  "curl https://example.com/admin/tool",
			want: nil,
		},
		{
			name: "quote-split sudo",
			cmd:  "s'u'do id",
			want: []string{"sudo"},
		},
		{
			name: "backslash-split sudo",
			cmd:  `s\udo id`,
			want: []string{"sudo"},
		},
		{
			name: "backslash-escaped su",
			cmd:  `\su -c id`,
			want: []string{"su"},
		},
		{
			name: "sh -c wrapped su",
			cmd:  `sh -c "su -c id"`,
			want: []string{"su"},
		},
		{
			name: "bash -lc wrapped sudo",
			cmd:  `bash -lc "sudo id"`,
			want: []string{"sudo"},
		},
		{
			name: "powershell -command wrapped su",
			cmd:  `powershell -command "su -c id"`,
			want: []string{"su"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := DetectPrivileges(tt.cmd)
			if !reflect.DeepEqual(got, tt.want) && (len(got) != 0 || len(tt.want) != 0) {
				t.Errorf("DetectPrivileges(%q) = %v, want %v", tt.cmd, got, tt.want)
			}
		})
	}
}

func TestContainsWordFold(t *testing.T) {
	t.Parallel()
	tests := []struct {
		s    string
		word string
		want bool
	}{
		{"sudo apt update", "sudo", true},
		{"SUDO apt update", "sudo", true},
		{"/usr/bin/sudo -n ls", "sudo", true},
		{"echo foo;sudo", "sudo", true},
		{"sudoers", "sudo", false},
		{"mysudo", "sudo", false},
		{"sudo_helper", "sudo", false},
		{"sudo1", "sudo", false},
		{"eval \"$(mise activate)\"", "eval", true},
		{"EVAL foo", "eval", true},
		{"eval_hook", "eval", false},
		{"reval", "eval", false},
		{"", "sudo", false},
		{"sudo", "", false},
	}
	for _, tt := range tests {
		if got := containsWordFold(tt.s, tt.word); got != tt.want {
			t.Errorf("containsWordFold(%q, %q) = %v, want %v", tt.s, tt.word, got, tt.want)
		}
	}
}
