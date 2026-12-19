// Package shell holds the hooks that tell unoops when a command runs.
package shell

import (
	_ "embed"
	"fmt"
	"strings"
)

//go:embed hook.bash
var bash string

//go:embed hook.zsh
var zsh string

//go:embed hook.ps1
var powershell string

// Init returns the script that enables protection in the given shell.
func Init(name, exe string) (string, error) {
	var s, quoted string
	switch name {
	case "bash", "zsh":
		s = bash
		if name == "zsh" {
			s = zsh
		}
		quoted = "'" + strings.ReplaceAll(strings.ReplaceAll(exe, `\`, "/"), "'", `'\''`) + "'"
	case "powershell", "pwsh":
		s = powershell
		quoted = "'" + strings.ReplaceAll(exe, "'", "''") + "'"
	default:
		return "", fmt.Errorf("unknown shell %q: use bash, zsh or powershell", name)
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "__UNOOPS__", quoted), nil
}

// Commands that only read, in any of the supported shells.
var readOnly = map[string]bool{
	"cd": true, "ls": true, "ll": true, "la": true, "dir": true, "pwd": true, "echo": true, "cat": true,
	"head": true, "less": true, "more": true, "grep": true, "rg": true, "wc": true,
	"which": true, "type": true, "whoami": true, "date": true, "clear": true, "cls": true, "history": true,
	"exit": true, "df": true, "du": true, "ps": true, "stat": true, "file": true, "unoops": true,
	"get-childitem": true, "get-content": true, "get-location": true, "set-location": true,
	"git status": true, "git log": true, "git show": true,
}

// ReadOnly reports whether a command line clearly cannot change files, so
// that everyday commands cost nothing. Anything doubtful counts as a change.
func ReadOnly(line string) bool {
	if strings.ContainsAny(line, "|&;<>`$(){}\n\r=") || strings.Contains(line, "--output") {
		return false
	}
	f := strings.Fields(strings.ToLower(line))
	if len(f) == 0 {
		return true
	}
	if f[0] == "git" && len(f) > 1 {
		return readOnly["git "+f[1]]
	}
	return readOnly[f[0]]
}
