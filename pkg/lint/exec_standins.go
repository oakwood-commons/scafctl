// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"mvdan.cc/sh/v3/syntax"
)

const (
	rulePreferProviderOverExec = "prefer-provider-over-exec"
	execCommandInput           = "command"
	execArgsInput              = "args"
	execShellInput             = "shell"
)

// execArg represents a single command argument extracted from either a parsed
// shell CallExpr or the exec provider's structured inputs.args list.
type execArg struct {
	val     string
	dynamic bool
}

// execPhaseContext identifies which solution section hosts an exec step so
// suggestions accurately reflect provider capabilities across phases.
type execPhaseContext int

const (
	execPhaseAction execPhaseContext = iota
	execPhaseResolver
	execPhaseTransform
	execPhaseCall
)

func (p execPhaseContext) isResolverPhase() bool {
	return p == execPhaseResolver || p == execPhaseTransform
}

// execStandinMatch describes a shell command covered by a deterministic
// first-party provider or workflow control-flow primitive.
type execStandinMatch struct {
	message    string
	suggestion string
}

// pureOutputFilterCommands lists stdout-shaping filter utilities commonly piped
// after a data-fetching CLI (such as 'curl ... | jq' or 'git tag | sort | tail')
// whose work is replaceable by a deterministic provider plus a CEL transform.
var pureOutputFilterCommands = map[string]bool{
	"awk":   true,
	"cut":   true,
	"egrep": true,
	"fgrep": true,
	"gawk":  true,
	"grep":  true,
	"head":  true,
	"jq":    true,
	"sed":   true,
	"sort":  true,
	"tail":  true,
	"tr":    true,
	"uniq":  true,
	"wc":    true,
	"yq":    true,
}

// lintPreferProviderOverExec warns when a literal 'exec' command invokes a
// standalone shell stand-in or OS-detection snippet directly covered by a
// deterministic built-in or official provider.
func lintPreferProviderOverExec(sol *solution.Solution, result *Result) {
	if sol == nil || result == nil {
		return
	}

	execDefaults := execPluginDefaults(sol)

	if sol.Spec.HasCalls() {
		for _, name := range sortedCallDefNames(sol.Spec.Calls) {
			def := sol.Spec.Calls[name]
			if def == nil || def.Provider != execProviderName {
				continue
			}
			// Call definitions do not inherit bundle.plugins defaults (matching MergePluginDefaults).
			lintExecStandinInputs(def.Inputs, nil, false, fmt.Sprintf("calls.%s", name), execPhaseCall, result)
		}
	}

	if sol.Spec.HasResolvers() {
		for _, name := range sortedResolverKeys(sol.Spec.Resolvers) {
			res := sol.Spec.Resolvers[name]
			if res == nil {
				continue
			}
			if res.Resolve != nil {
				for i := range res.Resolve.With {
					step := &res.Resolve.With[i]
					if step.Provider == execProviderName && step.Call == "" {
						lintExecStandinInputs(step.Inputs, execDefaults, false, fmt.Sprintf("resolvers.%s.resolve.with[%d]", name, i), execPhaseResolver, result)
					}
				}
			}
			if res.Transform != nil {
				for i := range res.Transform.With {
					step := &res.Transform.With[i]
					if step.Provider == execProviderName && step.Call == "" {
						lintExecStandinInputs(step.Inputs, execDefaults, false, fmt.Sprintf("resolvers.%s.transform.with[%d]", name, i), execPhaseTransform, result)
					}
				}
			}
		}
	}

	if sol.Spec.HasWorkflow() && sol.Spec.Workflow != nil {
		lintExecStandinActions("workflow.actions", sol.Spec.Workflow.Actions, execDefaults, true, result)
		// MergePluginDefaults merges bundle.plugins defaults into workflow.actions only, not workflow.finally.
		lintExecStandinActions("workflow.finally", sol.Spec.Workflow.Finally, nil, false, result)
	}
}

func lintExecStandinActions(prefix string, actions map[string]*action.Action, defaults map[string]*spec.ValueRef, allowNilInline bool, result *Result) {
	if len(actions) == 0 {
		return
	}
	names := make([]string, 0, len(actions))
	for name := range actions {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		act := actions[name]
		if act == nil || act.Provider != execProviderName || act.Call != "" {
			continue
		}
		lintExecStandinInputs(act.Inputs, defaults, allowNilInline, fmt.Sprintf("%s.%s", prefix, name), execPhaseAction, result)
	}
}

func lintExecStandinInputs(inlineInputs, defaults map[string]*spec.ValueRef, allowNilInline bool, baseLocation string, phase execPhaseContext, result *Result) {
	inputs := effectiveExecStepInputs(inlineInputs, defaults, allowNilInline)
	if len(inputs) == 0 {
		return
	}
	cmdRef := inputs[execCommandInput]
	if cmdRef == nil || cmdRef.Expr != nil || cmdRef.Tmpl != nil || cmdRef.Resolver != nil || cmdRef.Secret != nil || cmdRef.Token != nil {
		return
	}
	cmdStr, ok := cmdRef.Literal.(string)
	if !ok || strings.TrimSpace(cmdStr) == "" {
		return
	}

	extraArgs := extractExecArgs(inputs[execArgsInput])
	shellName := extractLiteralShellName(inputs[execShellInput])

	match, matched := matchExecCommandStandin(cmdStr, extraArgs, shellName, phase)
	if !matched {
		return
	}

	findingLocation := baseLocation
	if inlineInputs != nil && inlineInputs[execCommandInput] != nil {
		findingLocation = baseLocation + ".inputs." + execCommandInput
	}

	result.addFinding(
		SeverityWarning,
		"provider",
		findingLocation,
		match.message,
		match.suggestion,
		rulePreferProviderOverExec,
	)
}

func effectiveExecStepInputs(inlineInputs, defaults map[string]*spec.ValueRef, allowNilInline bool) map[string]*spec.ValueRef {
	if len(defaults) == 0 {
		return inlineInputs
	}
	if inlineInputs == nil && !allowNilInline {
		return nil
	}
	merged := maps.Clone(defaults)
	maps.Copy(merged, inlineInputs)
	return merged
}

func extractLiteralShellName(shellRef *spec.ValueRef) string {
	if shellRef == nil || shellRef.Expr != nil || shellRef.Tmpl != nil || shellRef.Resolver != nil {
		return ""
	}
	s, ok := shellRef.Literal.(string)
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func extractExecArgs(argsRef *spec.ValueRef) []execArg {
	if argsRef == nil {
		return nil
	}
	if argsRef.Expr != nil || argsRef.Tmpl != nil || argsRef.Resolver != nil || argsRef.Secret != nil || argsRef.Token != nil {
		return []execArg{{dynamic: true}}
	}
	switch v := argsRef.Literal.(type) {
	case []any:
		out := make([]execArg, 0, len(v))
		for _, elem := range v {
			if s, ok := elem.(string); ok {
				out = append(out, execArg{val: s})
			} else {
				out = append(out, execArg{dynamic: true})
			}
		}
		return out
	case []string:
		out := make([]execArg, 0, len(v))
		for _, s := range v {
			out = append(out, execArg{val: s})
		}
		return out
	default:
		return nil
	}
}

func matchExecCommandStandin(cmdStr string, extraArgs []execArg, shellName string, phase execPhaseContext) (execStandinMatch, bool) {
	if isNonPosixShell(shellName) {
		bin, tailArgs, ok := fallbackSingleCommand(cmdStr, extraArgs)
		if !ok {
			return execStandinMatch{}, false
		}
		return classifyStandaloneCommand(bin, tailArgs, false, phase)
	}

	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(cmdStr), "")
	if err != nil {
		bin, tailArgs, ok := fallbackSingleCommand(cmdStr, extraArgs)
		if !ok {
			return execStandinMatch{}, false
		}
		return classifyStandaloneCommand(bin, tailArgs, false, phase)
	}

	if bin, tailArgs, isPipeline, ok := extractStandalonePosixCommand(file, extraArgs); ok {
		if match, matched := classifyStandaloneCommand(bin, tailArgs, isPipeline, phase); matched {
			return match, true
		}
	}

	// Also detect shell OS-detection branching (uname or go env GOHOSTOS /
	// GOHOSTARCH) embedded inside multi-statement conditional/case scripts.
	return detectPosixOSBranching(file, extraArgs)
}

func isNonPosixShell(shellName string) bool {
	switch shellName {
	case "pwsh", "powershell", "cmd":
		return true
	default:
		return false
	}
}

func fallbackSingleCommand(cmdStr string, extraArgs []execArg) (string, []execArg, bool) {
	trimmed := strings.TrimSpace(cmdStr)
	if trimmed == "" || strings.ContainsAny(trimmed, "\n\r;|&<>(){}`$") {
		return "", nil, false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return "", nil, false
	}
	args := make([]execArg, 0, len(fields)+len(extraArgs))
	for _, f := range fields {
		unquoted := strings.Trim(f, `"'`)
		args = append(args, execArg{val: unquoted})
	}
	args = append(args, extraArgs...)
	return unwrapCommandArgs(args)
}

func extractStandalonePosixCommand(file *syntax.File, extraArgs []execArg) (bin string, tailArgs []execArg, isPipeline, ok bool) {
	if file == nil || len(file.Stmts) == 0 {
		return "", nil, false, false
	}

	stmts := make([]*syntax.Stmt, 0, len(file.Stmts))
	for _, st := range file.Stmts {
		if st == nil || st.Cmd == nil {
			continue
		}
		if isShellOptionSetStmt(st) {
			continue
		}
		stmts = append(stmts, st)
	}
	if len(stmts) != 1 {
		return "", nil, false, false
	}

	stmt := stmts[0]
	if stmt.Background {
		return "", nil, false, false
	}

	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		args := callExprToExecArgs(cmd)
		if stmt == file.Stmts[len(file.Stmts)-1] {
			args = append(args, extraArgs...)
		}
		unwrappedBin, unwrappedTail, valid := unwrapCommandArgs(args)
		return unwrappedBin, unwrappedTail, false, valid

	case *syntax.BinaryCmd:
		stages, validPipe := flattenPipeline(cmd)
		if !validPipe || len(stages) < 2 {
			return "", nil, false, false
		}
		firstCall, isCall := stages[0].Cmd.(*syntax.CallExpr)
		if !isCall {
			return "", nil, false, false
		}
		for _, downstream := range stages[1:] {
			dsCall, dsIsCall := downstream.Cmd.(*syntax.CallExpr)
			if !dsIsCall {
				return "", nil, false, false
			}
			dsBin, _, dsValid := unwrapCommandArgs(callExprToExecArgs(dsCall))
			if !dsValid || !pureOutputFilterCommands[dsBin] {
				return "", nil, false, false
			}
		}
		unwrappedBin, unwrappedTail, valid := unwrapCommandArgs(callExprToExecArgs(firstCall))
		return unwrappedBin, unwrappedTail, true, valid

	default:
		return "", nil, false, false
	}
}

func flattenPipeline(cmd *syntax.BinaryCmd) ([]*syntax.Stmt, bool) {
	if cmd == nil || (cmd.Op != syntax.Pipe && cmd.Op != syntax.PipeAll) {
		return nil, false
	}
	var stages []*syntax.Stmt
	if leftBin, ok := cmd.X.Cmd.(*syntax.BinaryCmd); ok {
		leftStages, valid := flattenPipeline(leftBin)
		if !valid {
			return nil, false
		}
		stages = append(stages, leftStages...)
	} else {
		stages = append(stages, cmd.X)
	}
	if rightBin, ok := cmd.Y.Cmd.(*syntax.BinaryCmd); ok {
		rightStages, valid := flattenPipeline(rightBin)
		if !valid {
			return nil, false
		}
		stages = append(stages, rightStages...)
	} else {
		stages = append(stages, cmd.Y)
	}
	return stages, true
}

func isShellOptionSetStmt(st *syntax.Stmt) bool {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Assigns) > 0 || len(st.Redirs) > 0 || len(call.Args) < 2 {
		return false
	}
	first, ok := wordLiteral(call.Args[0])
	if !ok || first != "set" {
		return false
	}
	expectOptName := false
	for _, w := range call.Args[1:] {
		lit, isLit := wordLiteral(w)
		if !isLit || lit == "" || lit == "--" || lit == "-" || lit == "+" {
			return false
		}
		if expectOptName {
			expectOptName = false
			continue
		}
		if lit == "-o" || lit == "+o" {
			expectOptName = true
			continue
		}
		if lit[0] != '-' && lit[0] != '+' {
			return false
		}
	}
	return !expectOptName
}

func detectPosixOSBranching(file *syntax.File, extraArgs []execArg) (execStandinMatch, bool) {
	if file == nil || len(file.Stmts) == 0 {
		return execStandinMatch{}, false
	}
	var found execStandinMatch
	var matched bool
	lastStmt := file.Stmts[len(file.Stmts)-1]

	syntax.Walk(file, func(node syntax.Node) bool {
		if matched {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok {
			return true
		}
		args := callExprToExecArgs(call)
		if lastStmt != nil && lastStmt.Cmd == call {
			args = append(args, extraArgs...)
		}
		bin, tailArgs, valid := unwrapCommandArgs(args)
		if !valid {
			return true
		}
		if m, ok := matchOSDetectionCall(bin, tailArgs); ok {
			found = m
			matched = true
			return false
		}
		return true
	})

	return found, matched
}

func callExprToExecArgs(call *syntax.CallExpr) []execArg {
	if call == nil || len(call.Args) == 0 {
		return nil
	}
	out := make([]execArg, 0, len(call.Args))
	for _, w := range call.Args {
		if lit, ok := wordLiteral(w); ok {
			out = append(out, execArg{val: lit})
		} else {
			out = append(out, execArg{dynamic: true})
		}
	}
	return out
}

func wordLiteral(w *syntax.Word) (string, bool) {
	if w == nil || len(w.Parts) == 0 {
		return "", false
	}
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dqPart := range p.Parts {
				lit, ok := dqPart.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func unwrapCommandArgs(args []execArg) (string, []execArg, bool) {
	i := 0
	for i < len(args) {
		if args[i].dynamic {
			return "", nil, false
		}
		bin := normalizeExecCommandName(args[i].val)
		if bin == "" {
			return "", nil, false
		}

		switch bin {
		case "env":
			i++
			for i < len(args) && !args[i].dynamic {
				tok := args[i].val
				if tok == "--" {
					i++
					break
				}
				if tok == "-u" || tok == "--unset" || tok == "-C" || tok == "--chdir" || tok == "-S" || tok == "--split-string" {
					i += 2
					continue
				}
				if strings.HasPrefix(tok, "-") || isEnvAssignmentToken(tok) {
					i++
					continue
				}
				break
			}
			continue

		case "command":
			// 'command -v foo' / 'command -V foo' probes PATH existence without executing foo.
			j := i + 1
			for j < len(args) && !args[j].dynamic {
				tok := args[j].val
				if tok == "--" {
					j++
					break
				}
				if strings.HasPrefix(tok, "-") {
					if strings.ContainsAny(tok[1:], "vV") {
						return "", nil, false
					}
					j++
					continue
				}
				break
			}
			i = j
			continue

		default:
			return bin, args[i+1:], true
		}
	}
	return "", nil, false
}

func isEnvAssignmentToken(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		ch := tok[i]
		if i == 0 && ch >= '0' && ch <= '9' {
			return false
		}
		if (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') && ch != '_' {
			return false
		}
	}
	return true
}

func normalizeExecCommandName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	lower := strings.ToLower(s)
	lower = strings.TrimSuffix(lower, ".exe")
	return lower
}

func classifyStandaloneCommand(bin string, tailArgs []execArg, isPipeline bool, phase execPhaseContext) (execStandinMatch, bool) {
	switch bin {
	case "curl", "wget":
		return execStandinMatch{
			message:    fmt.Sprintf("exec command invokes '%s'; prefer the deterministic 'http' provider over shell HTTP clients", bin),
			suggestion: "Replace 'provider: exec' with 'provider: http' (supports typed methods, headers, authProvider/tkn:, retries, and autoParseJson; works on the API server where 'exec' is disabled)",
		}, true

	case "git":
		subcmd := extractGitSubcommand(tailArgs)
		switch subcmd {
		case "rev-parse":
			suggestion := "Replace 'provider: exec' with 'provider: git' (use 'operation: branch' for currentBranch or 'operation: log' for commit SHAs; cross-platform and API-compatible)"
			if phase == execPhaseTransform {
				suggestion = "Move this Git query to 'resolve.with' (or a separate resolver) with 'provider: git' ('operation: branch' for currentBranch or 'operation: log' for commit SHAs; 'git' supports 'from' and 'action', not 'transform')"
			}
			return execStandinMatch{
				message:    "exec command invokes 'git rev-parse'; prefer the deterministic 'git' provider over shelling out to git",
				suggestion: suggestion,
			}, true
		case "status", "branch", "tag", "clone":
			suggestion := fmt.Sprintf("Replace 'provider: exec' with 'provider: git' ('operation: %s') for typed, cross-platform Git operations", subcmd)
			if phase == execPhaseTransform {
				if subcmd == "clone" {
					suggestion = "Move repository cloning to 'workflow.actions' or 'resolve.with' with 'provider: git' ('operation: clone'; 'git' supports 'from' and 'action', not 'transform')"
				} else {
					suggestion = fmt.Sprintf("Move this Git query to 'resolve.with' (or a separate resolver) with 'provider: git' ('operation: %s'; 'git' supports 'from' and 'action', not 'transform')", subcmd)
				}
			}
			return execStandinMatch{
				message:    fmt.Sprintf("exec command invokes 'git %s'; prefer the deterministic 'git' provider over shelling out to git", subcmd),
				suggestion: suggestion,
			}, true
		}

	case "gh":
		if writeOnly, ok := extractGitHubSubcommand(tailArgs); ok {
			suggestion := "Replace 'provider: exec' with 'provider: github' (typed repo, issue, PR, release, and api_call operations paired with the 'github' auth handler)"
			if writeOnly && phase.isResolverPhase() {
				suggestion = "Move side-effecting GitHub mutation to 'workflow.actions' and replace 'provider: exec' with 'provider: github' (typed repo, issue, PR, release, and api_call operations paired with the 'github' auth handler)"
			}
			return execStandinMatch{
				message:    "exec command invokes 'gh'; prefer the deterministic 'github' provider over shelling out to the GitHub CLI",
				suggestion: suggestion,
			}, true
		}

	case "mkdir":
		if !isPipeline && len(tailArgs) > 0 {
			suggestion := "Replace 'provider: exec' with 'provider: directory' ('operation: mkdir', 'createDirs: true') for cross-platform, API-compatible directory creation"
			if phase.isResolverPhase() {
				suggestion = "Move side-effecting directory creation to 'workflow.actions' and replace 'provider: exec' with 'provider: directory' ('operation: mkdir', 'createDirs: true')"
			}
			return execStandinMatch{
				message:    "exec command invokes standalone 'mkdir'; prefer the deterministic 'directory' provider over shell directory creation",
				suggestion: suggestion,
			}, true
		}

	case "rm":
		if !isPipeline && len(tailArgs) > 0 {
			prefix := "Replace 'provider: exec' with"
			if phase.isResolverPhase() {
				prefix = "Move side-effecting deletion to 'workflow.actions' and replace 'provider: exec' with"
			}
			if rmHasRecursiveFlag(tailArgs) {
				return execStandinMatch{
					message:    "exec command invokes standalone 'rm'; prefer the deterministic 'directory' or 'file' provider over shell deletion",
					suggestion: prefix + " 'provider: directory' ('operation: rmdir', 'force: true') for directories or 'provider: file' ('operation: delete') for individual files (guard optional paths with 'when: {expr: filepath.exists(...)}')",
				}, true
			}
			return execStandinMatch{
				message:    "exec command invokes standalone 'rm'; prefer the deterministic 'file' or 'directory' provider over shell deletion",
				suggestion: prefix + " 'provider: file' ('operation: delete') for files or 'provider: directory' ('operation: rmdir') for empty directories (guard optional paths with 'when: {expr: filepath.exists(...)}')",
			}, true
		}

	case "cosign":
		if subcmd := extractCosignSubcommand(tailArgs); subcmd != "" {
			suggestion := fmt.Sprintf("Replace 'provider: exec' with 'provider: cosign' ('operation: %s' in 'workflow.actions') for in-process signing/blob verification without an external cosign binary", subcmd)
			if phase.isResolverPhase() {
				suggestion = fmt.Sprintf("Move side-effecting '%s' step to 'workflow.actions' and replace 'provider: exec' with 'provider: cosign' ('operation: %s')", subcmd, subcmd)
			}
			return execStandinMatch{
				message:    fmt.Sprintf("exec command invokes 'cosign %s'; prefer the deterministic 'cosign' provider over shelling out to the cosign CLI", subcmd),
				suggestion: suggestion,
			}, true
		}

	case "crane", "skopeo":
		if writeOnly, ok := extractOCISubcommand(bin, tailArgs); ok {
			suggestion := "Replace 'provider: exec' with 'provider: oci' for daemonless, cross-platform OCI image and artifact operations"
			switch {
			case writeOnly && phase.isResolverPhase():
				suggestion = "Move side-effecting OCI operation to 'workflow.actions' and replace 'provider: exec' with 'provider: oci' for daemonless, cross-platform OCI image and artifact operations"
			case phase == execPhaseTransform:
				suggestion = "Move this OCI query to 'resolve.with' (or a separate resolver) with 'provider: oci' ('oci' supports 'from' and 'action', not 'transform')"
			}
			return execStandinMatch{
				message:    fmt.Sprintf("exec command invokes '%s'; prefer the deterministic 'oci' provider over shelling out to container registry CLIs", bin),
				suggestion: suggestion,
			}, true
		}
	}

	return matchOSDetectionCall(bin, tailArgs)
}

func matchOSDetectionCall(bin string, tailArgs []execArg) (execStandinMatch, bool) {
	switch bin {
	case "uname":
		if isUnamePlatformArgs(tailArgs) {
			return execStandinMatch{
				message:    "exec command invokes 'uname' for platform detection; prefer the 'metadata' provider and 'when' conditions over shell OS branching",
				suggestion: "Resolve host platform info with 'provider: metadata' (exposes '.os' and '.arch') and branch declaratively using 'when' clauses or CEL expressions instead of shell conditionals",
			}, true
		}

	case "go":
		if envVar := extractGoHostEnvVar(tailArgs); envVar != "" {
			return execStandinMatch{
				message:    fmt.Sprintf("exec command invokes 'go env %s' for platform detection; prefer the 'metadata' provider and 'when' conditions over shell OS branching", envVar),
				suggestion: "Resolve host platform info with 'provider: metadata' (exposes '.os' and '.arch') and branch declaratively using 'when' clauses or CEL expressions instead of shell conditionals",
			}, true
		}
	}
	return execStandinMatch{}, false
}

func isUnamePlatformArgs(args []execArg) bool {
	if len(args) == 0 {
		return true
	}
	for _, a := range args {
		if a.dynamic {
			return false
		}
		tok := a.val
		switch tok {
		case "--kernel-name", "--machine", "--processor", "--hardware-platform", "--operating-system":
			continue
		}
		if len(tok) < 2 || tok[0] != '-' || tok[1] == '-' {
			return false
		}
		for i := 1; i < len(tok); i++ {
			switch tok[i] {
			case 's', 'm', 'p', 'i', 'o':
			default:
				return false
			}
		}
	}
	return true
}

func extractCosignSubcommand(args []execArg) string {
	for i := 0; i < len(args); i++ {
		if args[i].dynamic {
			return ""
		}
		tok := args[i].val
		if tok == "" {
			continue
		}
		switch tok {
		case "--key", "--cert", "--cert-chain", "--sk", "--slot", "--id-token", "--identity-token",
			"--oidc-issuer", "--oidc-client-id", "--oidc-provider", "--fulcio-url", "--rekor-url",
			"--output-signature", "--output-certificate", "--bundle", "--timeout", "-a", "--annotations",
			"--registry-username", "--registry-password", "--attachment", "--payload":
			i++
			continue
		case "--":
			if i+1 < len(args) && !args[i+1].dynamic {
				tok = args[i+1].val
			} else {
				return ""
			}
		default:
			if strings.HasPrefix(tok, "-") {
				continue
			}
		}
		switch tok {
		case "sign", "sign-blob", "verify-blob":
			return tok
		default:
			return ""
		}
	}
	return ""
}

func extractGitSubcommand(args []execArg) string {
	for i := 0; i < len(args); i++ {
		if args[i].dynamic {
			return ""
		}
		tok := args[i].val
		if tok == "" {
			continue
		}
		switch tok {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env":
			i++
			continue
		case "--":
			if i+1 < len(args) && !args[i+1].dynamic {
				return args[i+1].val
			}
			return ""
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		return tok
	}
	return ""
}

func extractGoHostEnvVar(args []execArg) string {
	i := 0
	for i < len(args) {
		if args[i].dynamic {
			return ""
		}
		tok := args[i].val
		if tok == "-C" {
			i += 2
			continue
		}
		if strings.HasPrefix(tok, "-C=") {
			i++
			continue
		}
		break
	}
	if i >= len(args) || args[i].dynamic || args[i].val != "env" {
		return ""
	}
	for j := i + 1; j < len(args); j++ {
		if args[j].dynamic {
			continue
		}
		tok := args[j].val
		if tok == "-w" || tok == "-u" {
			return ""
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		if tok == "GOHOSTOS" || tok == "GOHOSTARCH" {
			return tok
		}
	}
	return ""
}

func rmHasRecursiveFlag(args []execArg) bool {
	for _, a := range args {
		if a.dynamic {
			continue
		}
		tok := a.val
		if tok == "--" {
			return false
		}
		if tok == "--recursive" {
			return true
		}
		if strings.HasPrefix(tok, "-") && !strings.HasPrefix(tok, "--") && strings.ContainsAny(tok[1:], "rR") {
			return true
		}
	}
	return false
}

func extractGitHubSubcommand(args []execArg) (writeOnly, ok bool) {
	top, rest, found := nextPositionalSubcommand(args, isGHGlobalValueFlag)
	if !found {
		return false, false
	}
	if top == "api" {
		return matchGitHubAPISubcommand(rest)
	}
	act, _, found := nextPositionalSubcommand(rest, isGHGlobalValueFlag)
	if !found {
		return false, false
	}
	switch top + " " + act {
	case "repo view", "issue view", "issue list", "pr view", "pr list", "pr checks",
		"release view", "release list", "label list", "run list", "run view", "variable list":
		return false, true
	case "repo create", "repo edit", "repo fork", "repo archive",
		"issue create", "issue edit", "issue close", "issue reopen", "issue comment",
		"pr create", "pr edit", "pr close", "pr merge", "pr comment",
		"release create", "release edit", "release delete",
		"label create", "label edit", "label delete",
		"workflow run", "run cancel", "run rerun", "variable set", "variable delete":
		return true, true
	}
	return false, false
}

func matchGitHubAPISubcommand(args []execArg) (writeOnly, ok bool) {
	method, hasBody, endpoint := "", false, ""
	for i := 0; i < len(args); i++ {
		if args[i].dynamic {
			if endpoint == "" {
				return false, false
			}
			continue
		}
		tok := args[i].val
		switch {
		case tok == "":
			continue
		case tok == "-h" || tok == "--help":
			return false, false
		case tok == "-X" || tok == "--method":
			if i+1 < len(args) && !args[i+1].dynamic {
				method = strings.ToUpper(args[i+1].val)
			}
			i++
		case strings.HasPrefix(tok, "--method="):
			method = strings.ToUpper(strings.TrimPrefix(tok, "--method="))
		case strings.HasPrefix(tok, "-X") && len(tok) > 2:
			method = strings.ToUpper(tok[2:])
		case tok == "-f" || tok == "--raw-field" || tok == "-F" || tok == "--field" || tok == "--input":
			hasBody = true
			i++
		case strings.HasPrefix(tok, "--raw-field=") || strings.HasPrefix(tok, "--field=") || strings.HasPrefix(tok, "--input=") ||
			(strings.HasPrefix(tok, "-f") && len(tok) > 2) || (strings.HasPrefix(tok, "-F") && len(tok) > 2):
			hasBody = true
		case isGHAPIValueFlag(tok):
			i++
		case tok == "--":
			if i+1 < len(args) && !args[i+1].dynamic && endpoint == "" {
				endpoint = args[i+1].val
				i++
			}
		case !strings.HasPrefix(tok, "-") && endpoint == "":
			endpoint = tok
		}
	}
	ep := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(endpoint)), "/")
	if ep == "" || ep == "graphql" || strings.HasSuffix(ep, "/graphql") {
		return false, false
	}
	return (method != "" && method != "GET" && method != "HEAD") || (method == "" && hasBody), true
}

func extractOCISubcommand(bin string, args []execArg) (writeOnly, ok bool) {
	switch bin {
	case "crane":
		subcmd, rest, found := nextPositionalSubcommand(args, func(f string) bool { return f == "--platform" })
		if !found || hasUnsupportedCraneFlag(subcmd, rest) {
			return false, false
		}
		switch subcmd {
		case "digest", "manifest", "config", "ls", "catalog", "validate", "blob":
			return false, true
		case "pull", "push", "copy", "cp", "append", "mutate", "tag", "index", "export", "flatten", "rebase", "delete":
			return true, true
		}
	case "skopeo":
		subcmd, rest, found := nextPositionalSubcommand(args, isSkopeoValueFlag)
		if !found {
			return false, false
		}
		switch subcmd {
		case "inspect", "list-tags":
			return false, hasOnlyDockerRegistryTargets(rest, 1)
		case "delete":
			return true, hasOnlyDockerRegistryTargets(rest, 1)
		case "copy":
			return true, hasOnlyDockerRegistryTargets(rest, 2)
		}
	}
	return false, false
}

func hasUnsupportedCraneFlag(subcmd string, args []execArg) bool {
	for i := 0; i < len(args); i++ {
		if args[i].dynamic {
			continue
		}
		tok := strings.ToLower(strings.TrimSpace(args[i].val))
		if tok == "--" {
			break
		}
		if tok == "--tarball" || strings.HasPrefix(tok, "--tarball=") {
			return true
		}
		if subcmd == "push" {
			if tok == "--index" {
				return true
			}
			if strings.HasPrefix(tok, "--index=") {
				if enabled, err := strconv.ParseBool(strings.TrimPrefix(tok, "--index=")); err != nil || enabled {
					return true
				}
			}
		}
		if subcmd == "pull" {
			if tok == "--format" && (i+1 >= len(args) || args[i+1].dynamic || strings.ToLower(strings.TrimSpace(args[i+1].val)) != "tarball") {
				return true
			}
			if strings.HasPrefix(tok, "--format=") && strings.TrimPrefix(tok, "--format=") != "tarball" {
				return true
			}
		}
	}
	return false
}

// hasOnlyDockerRegistryTargets verifies that a skopeo subcommand's positional
// image arguments equal wantCount and every target uses the remote 'docker://'
// registry transport (excluding local 'oci:', 'oci-archive:', 'dir:',
// 'docker-archive:', 'docker-daemon:', 'containers-storage:', etc.).
func hasOnlyDockerRegistryTargets(args []execArg, wantCount int) bool {
	targets := 0
	afterDoubleDash := false
	for i := 0; i < len(args); i++ {
		if args[i].dynamic {
			return false
		}
		tok := strings.TrimSpace(args[i].val)
		if tok == "" {
			continue
		}
		if !afterDoubleDash {
			if tok == "-h" || tok == "--help" {
				return false
			}
			if tok == "--" {
				afterDoubleDash = true
				continue
			}
			if isSkopeoValueFlag(tok) {
				i++
				continue
			}
			if strings.HasPrefix(tok, "-") {
				continue
			}
		}
		if !strings.HasPrefix(strings.ToLower(tok), "docker://") {
			return false
		}
		targets++
	}
	return targets == wantCount
}

func nextPositionalSubcommand(args []execArg, isValueFlag func(string) bool) (string, []execArg, bool) {
	for i := 0; i < len(args); i++ {
		if args[i].dynamic {
			return "", nil, false
		}
		tok := args[i].val
		if tok == "" {
			continue
		}
		if tok == "-h" || tok == "--help" || tok == "--version" {
			return "", nil, false
		}
		if isValueFlag(tok) {
			i++
			continue
		}
		if tok == "--" {
			if i+1 < len(args) && !args[i+1].dynamic {
				return args[i+1].val, args[i+2:], true
			}
			return "", nil, false
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		return tok, args[i+1:], true
	}
	return "", nil, false
}

func isGHGlobalValueFlag(tok string) bool {
	return tok == "-R" || tok == "--repo" || tok == "--hostname"
}

func isGHAPIValueFlag(tok string) bool {
	switch tok {
	case "-H", "--header", "-q", "--jq", "-t", "--template", "--cache", "--hostname", "-p", "--preview":
		return true
	}
	return false
}

func isSkopeoValueFlag(tok string) bool {
	switch tok {
	case "--additional-tag", "--authfile", "--cert-dir", "--command-timeout", "--creds",
		"--decryption-key", "--dest-authfile", "--dest-cert-dir", "--dest-compress-format",
		"--dest-compress-level", "--dest-creds", "--dest-password", "--dest-registry-token",
		"--dest-shared-blob-dir", "--dest-username", "--digestfile", "--encryption-key",
		"-f", "--format", "--log-level", "--multi-arch", "--override-arch", "--override-os",
		"--override-variant", "--password", "--policy", "--registries.d", "--retry-times",
		"--sign-by", "--sign-by-sigstore", "--sign-by-sigstore-param-file", "--sign-identity",
		"--sign-passphrase-file", "--signing-passphrase-file", "--src-authfile", "--src-cert-dir",
		"--src-creds", "--src-password", "--src-registry-token", "--src-shared-blob-dir",
		"--src-username", "--tmpdir", "--username":
		return true
	}
	return false
}
