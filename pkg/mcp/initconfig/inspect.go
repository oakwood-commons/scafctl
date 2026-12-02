// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package initconfig

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// MaxInspectConfigBytes bounds how many bytes InspectConfigs reads from a harness config file.
const MaxInspectConfigBytes = 4 << 20

// ConfigInspection describes one discovered MCP harness configuration file
// and any server entry matching the target binary.
type ConfigInspection struct {
	Target    Target   `json:"target" yaml:"target" doc:"Target harness identifier" maxLength:"32" example:"vscode"`
	Scope     Scope    `json:"scope" yaml:"scope" doc:"Configuration scope (project or user)" maxLength:"16" example:"project"`
	Path      string   `json:"path" yaml:"path" doc:"Configuration file path" maxLength:"4096" example:".vscode/mcp.json"`
	ParseErr  error    `json:"-" yaml:"-"`
	Found     bool     `json:"found" yaml:"found" doc:"Whether an MCP server entry for the binary was found"`
	ServerKey string   `json:"serverKey,omitempty" yaml:"serverKey,omitempty" doc:"Matched MCP server key" maxLength:"128" example:"scafctl"`
	Command   string   `json:"command,omitempty" yaml:"command,omitempty" doc:"Configured executable command or path" maxLength:"4096" example:"scafctl"`
	Args      []string `json:"args,omitempty" yaml:"args,omitempty" doc:"Configured command arguments" maxItems:"32"`
}

// InspectConfigs discovers existing project- and user-scope MCP configuration
// files across all supported harnesses without mutating disk, returning parse
// status and any server entry matching binaryName.
func InspectConfigs(ctx context.Context, env Env, binaryName string) []ConfigInspection {
	if ctx == nil {
		ctx = context.Background()
	}
	bin := cleanBin(settings.BinaryNameFromContext(ctx), true)
	if binaryName != "" {
		bin = cleanBin(binaryName, true)
	}
	skillID := SkillName(bin)
	cmdPrefix := settings.CommandPrefixFromContext(ctx)
	resolved := resolveEnv(env)

	out := make([]ConfigInspection, 0, len(harnesses)*2)
	seenPaths := make(map[string]bool, len(harnesses)*2)

	for _, scope := range []Scope{ScopeProject, ScopeUser} {
		for _, h := range harnesses {
			if ctx.Err() != nil {
				return out
			}
			plan, err := resolveTargetPlan(h.target, scope, bin, skillID, cmdPrefix, resolved)
			if err != nil || plan.configPath == "" {
				continue
			}
			cleanPath := filepath.Clean(plan.configPath)
			if seenPaths[cleanPath] {
				continue
			}

			raw, exists, readErr := readExistingScopedFile(plan.configPath)
			if !exists && readErr == nil {
				continue
			}
			seenPaths[cleanPath] = true

			item := ConfigInspection{
				Target: h.target,
				Scope:  scope,
				Path:   plan.configPath,
			}
			if readErr != nil {
				item.ParseErr = readErr
				out = append(out, item)
				continue
			}

			rootMap, parseErr := parseAndVerifyJSONC(raw, plan.spec.parentKey)
			if parseErr != nil {
				item.ParseErr = parseErr
				out = append(out, item)
				continue
			}

			parentMap, _ := rootMap[plan.spec.parentKey].(map[string]any)
			if serverKey, cmd, args, ok := matchServerEntry(parentMap, bin); ok {
				item.Found = true
				item.ServerKey = serverKey
				item.Command = cmd
				item.Args = args
			}
			out = append(out, item)
		}
	}

	return out
}

func readExistingScopedFile(fullPath string) ([]byte, bool, error) {
	cleanPath := filepath.Clean(fullPath)
	lfi, lstatErr := os.Lstat(cleanPath)
	if lstatErr != nil {
		if errors.Is(lstatErr, fs.ErrNotExist) {
			return nil, false, nil
		}
		if pfi, pErr := os.Stat(filepath.Dir(cleanPath)); errors.Is(pErr, fs.ErrNotExist) || (pErr == nil && !pfi.IsDir()) {
			return nil, false, nil
		}
		return nil, true, lstatErr
	}
	if lfi.Mode()&os.ModeSymlink != 0 {
		return nil, true, ErrSymlink
	}
	if lfi.IsDir() {
		return nil, true, errors.New("configuration path is a directory")
	}
	if !lfi.Mode().IsRegular() {
		return nil, true, errors.New("configuration path is not a regular file")
	}

	parentDir := filepath.Dir(cleanPath)
	if resolvedParent, evalErr := filepath.EvalSymlinks(parentDir); evalErr == nil {
		parentDir = resolvedParent
	}

	root, err := os.OpenRoot(parentDir)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = root.Close() }()

	base := filepath.Base(cleanPath)
	fi, err := root.Lstat(base)
	if err != nil {
		return nil, true, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, true, ErrSymlink
	}
	if !fi.Mode().IsRegular() {
		return nil, true, errors.New("configuration path is not a regular file")
	}

	f, err := root.Open(base)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, MaxInspectConfigBytes+1))
	if err != nil {
		return nil, true, err
	}
	if len(data) > MaxInspectConfigBytes {
		return nil, true, errors.New("configuration file exceeds maximum supported size")
	}
	return data, true, nil
}

func matchServerEntry(parentMap map[string]any, bin string) (string, string, []string, bool) {
	if len(parentMap) == 0 {
		return "", "", nil, false
	}

	// Prefer exact key match first so deterministic key ordering holds.
	if entry, ok := parentMap[bin]; ok {
		cmd, args := extractCommandAndArgs(entry)
		return bin, cmd, args, true
	}

	keys := make([]string, 0, len(parentMap))
	for k := range parentMap {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, k := range keys {
		cmd, args := extractCommandAndArgs(parentMap[k])
		if strings.EqualFold(k, bin) {
			return k, cmd, args, true
		}
		if cmd != "" && strings.EqualFold(cleanBin(cmd, true), bin) && hasMCPServeArgs(args) {
			return k, cmd, args, true
		}
		if script, dialect, isShell := ExtractShellInlineScript(cmd, args); isShell {
			if _, _, matched := ParseShellMCPServe(script, dialect, bin); matched {
				return k, cmd, args, true
			}
		}
	}
	return "", "", nil, false
}

// ShellDialect identifies the quoting rules of a shell wrapper.
type ShellDialect int

// Supported shell wrapper dialects.
const (
	ShellDialectNone ShellDialect = iota
	ShellDialectPOSIX
	ShellDialectCmd
	ShellDialectPowerShell
)

// ExtractShellInlineScript reports whether cmdStr is a supported shell wrapper
// (sh, bash, zsh, dash, ksh, cmd, pwsh, powershell), its ShellDialect, and the
// inline command string passed via -c / /c / -Command.
func ExtractShellInlineScript(cmdStr string, args []string) (string, ShellDialect, bool) {
	if cmdStr == "" {
		return "", ShellDialectNone, false
	}
	base := cleanShellBinaryBase(cmdStr)
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh":
		for i := 0; i+1 < len(args); i++ {
			flag := args[i]
			if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.ContainsRune(flag[1:], 'c') {
				return args[i+1], ShellDialectPOSIX, true
			}
		}
		return "", ShellDialectPOSIX, true
	case "cmd":
		for i := 0; i+1 < len(args); i++ {
			if strings.EqualFold(args[i], "/c") || strings.EqualFold(args[i], "/k") {
				return strings.Join(args[i+1:], " "), ShellDialectCmd, true
			}
		}
		return "", ShellDialectCmd, true
	case "pwsh", "powershell":
		for i := 0; i+1 < len(args); i++ {
			flag := strings.ToLower(args[i])
			if flag == "-c" || flag == "-command" {
				return strings.Join(args[i+1:], " "), ShellDialectPowerShell, true
			}
		}
		return "", ShellDialectPowerShell, true
	default:
		return "", ShellDialectNone, false
	}
}

// ParseShellMCPServe classifies an inline shell command string without simulating
// shell execution:
//   - matched=false when quotes are unterminated or '<binName> ... mcp serve' is absent;
//   - matched=true, complexScript=false, simpleTarget!= "" for a single literal
//     '<binName> [args...] mcp serve' command whose binary path can be checked directly;
//   - matched=true, complexScript=true when multi-statement operators, variable
//     expansions, env assignments, or shell escapes surround '<binName> ... mcp serve'.
func ParseShellMCPServe(script string, dialect ShellDialect, binName string) (string, bool, bool) {
	if script == "" || binName == "" {
		return "", false, false
	}
	want := cleanShellBinaryBase(binName)
	var clauses [][]string
	var curClause []string
	var curWord strings.Builder
	inSingle := false
	inDouble := false
	wordStarted := false
	isComplex := false

	flushWord := func() {
		if wordStarted || curWord.Len() > 0 {
			curClause = append(curClause, curWord.String())
			curWord.Reset()
			wordStarted = false
		}
	}
	flushClause := func() {
		flushWord()
		if len(curClause) > 0 {
			clauses = append(clauses, curClause)
			curClause = nil
		}
	}

	for i := 0; i < len(script); i++ {
		ch := script[i]
		if inSingle {
			if dialect == ShellDialectPowerShell && ch == '\'' && i+1 < len(script) && script[i+1] == '\'' {
				i++
				curWord.WriteByte('\'')
				continue
			}
			if ch == '\'' {
				inSingle = false
			} else {
				curWord.WriteByte(ch)
			}
			continue
		}
		if inDouble {
			switch {
			case ch == '"':
				inDouble = false
			case dialect == ShellDialectPOSIX && ch == '\\' && i+1 < len(script):
				isComplex = true
				i++
				curWord.WriteByte(script[i])
			case dialect == ShellDialectPowerShell && ch == '`' && i+1 < len(script):
				isComplex = true
				i++
				curWord.WriteByte(script[i])
			case dialect != ShellDialectPOSIX && ch == '\\' && i+1 < len(script) && script[i+1] == '"':
				i++
				curWord.WriteByte('"')
			case dialect != ShellDialectCmd && ch == '$':
				isComplex = true
				curWord.WriteByte(ch)
			case dialect == ShellDialectCmd && ch == '%':
				isComplex = true
				curWord.WriteByte(ch)
			default:
				curWord.WriteByte(ch)
			}
			continue
		}
		switch {
		case ch == '\'' && dialect != ShellDialectCmd:
			inSingle = true
			wordStarted = true
		case ch == '"':
			inDouble = true
			wordStarted = true
		case ch == ' ' || ch == '\t':
			flushWord()
		case dialect == ShellDialectPowerShell && ch == '&' && len(curClause) == 0 && !wordStarted && (i+1 >= len(script) || script[i+1] != '&'):
			continue
		case ch == '&' || ch == '|' || ch == '\r' || ch == '\n' || (ch == ';' && dialect != ShellDialectCmd):
			isComplex = true
			flushClause()
		case dialect == ShellDialectPOSIX && ch == '\\':
			isComplex = true
			wordStarted = true
			if i+1 < len(script) {
				i++
				curWord.WriteByte(script[i])
			}
		case ch == '$' || ch == '%' || ch == '~' || ch == '`' || ch == '^' || ch == '(' || ch == ')' || ch == '<' || ch == '>':
			isComplex = true
			wordStarted = true
			curWord.WriteByte(ch)
		default:
			wordStarted = true
			curWord.WriteByte(ch)
		}
	}
	if (inSingle || inDouble) && dialect != ShellDialectCmd {
		return "", false, false
	}
	flushClause()

	if !isComplex && len(clauses) == 1 {
		words := clauses[0]
		if len(words) > 0 && strings.EqualFold(words[0], "exec") {
			words = words[1:]
		}
		switch {
		case len(words) > 0 && strings.Contains(words[0], "=") && !filepath.IsAbs(words[0]):
			isComplex = true //nolint:ineffassign // documents transition to complex-clause matching below
		case len(words) >= 3 && words[0] != "" && cleanShellBinaryBase(words[0]) == want && hasMCPServeArgs(words[1:]):
			return words[0], false, true
		default:
			return "", false, false
		}
	}

	for _, clause := range clauses {
		cmdIdx := 0
		for cmdIdx < len(clause) {
			low := strings.ToLower(clause[cmdIdx])
			if low == "export" || low == "set" || low == "exec" || low == "env" || low == "command" {
				cmdIdx++
				continue
			}
			if eq := strings.IndexByte(clause[cmdIdx], '='); eq > 0 && !strings.HasPrefix(clause[cmdIdx], "-") && !strings.ContainsAny(clause[cmdIdx][:eq], `/\:`) {
				cmdIdx++
				continue
			}
			break
		}
		if cmdIdx < len(clause) && clause[cmdIdx] != "" && cleanShellBinaryBase(clause[cmdIdx]) == want && hasMCPServeArgs(clause[cmdIdx+1:]) {
			return "", true, true
		}
	}
	return "", false, false
}

func cleanShellBinaryBase(raw string) string {
	return strings.ToLower(strings.TrimSuffix(filepath.Base(strings.ReplaceAll(raw, `\`, `/`)), ".exe"))
}

func extractCommandAndArgs(entry any) (string, []string) {
	m, ok := entry.(map[string]any)
	if !ok || m == nil {
		return "", nil
	}

	switch rawCmd := m["command"].(type) {
	case string:
		return rawCmd, toStringSlice(m["args"])
	case []any:
		parts := toStringSlice(rawCmd)
		if len(parts) == 0 {
			return "", nil
		}
		return parts[0], parts[1:]
	default:
		return "", toStringSlice(m["args"])
	}
}

func toStringSlice(raw any) []string {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, isStr := item.(string); isStr {
			out = append(out, s)
		}
	}
	return out
}

func hasMCPServeArgs(args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "mcp" && args[i+1] == "serve" {
			return true
		}
	}
	return false
}
