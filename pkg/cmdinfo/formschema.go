// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cmdinfo

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	commandFormSchemaDraftURI = "https://json-schema.org/draft/2020-12/schema"
	commandFormArgStyle       = "flags"
	commandFormActionLabel    = "build"
	maskedSecretPlaceholder   = "********"
)

// sensitiveFlagTokens identifies CLI flag names that carry secret material and
// must be masked with writeOnly + password format in generated x-kvx-form schemas.
var sensitiveFlagTokens = []string{
	"password",
	"secret",
	"token",
	"api-key",
	"apikey",
	"credential",
	"private-key",
	"passphrase",
}

// InteractiveCommandInfo extends CommandInfo with usage, examples, and a
// per-command x-kvx-form JSON Schema for interactive CLI command exploration.
type InteractiveCommandInfo struct {
	CommandInfo
	Usage      string         `json:"usage,omitempty" yaml:"usage,omitempty" doc:"Command usage synopsis"`
	Examples   string         `json:"examples,omitempty" yaml:"examples,omitempty" doc:"Example invocations"`
	FormSchema map[string]any `json:"formSchema,omitempty" yaml:"formSchema,omitempty" doc:"JSON Schema with x-kvx-form metadata for interactive flag editing"`
}

// CollectInteractiveCommands walks a Cobra command tree and returns enriched
// command entries including per-command x-kvx-form flag schemas for interactive
// exploration.
func CollectInteractiveCommands(root *cobra.Command, leafOnly bool) []InteractiveCommandInfo {
	cobraMu.Lock()
	defer cobraMu.Unlock()

	var commands []InteractiveCommandInfo
	walkCommandTree(root, "", "", leafOnly, func(cmd *cobra.Command, info CommandInfo) {
		commands = append(commands, InteractiveCommandInfo{
			CommandInfo: info,
			Usage:       cmd.UseLine(),
			Examples:    strings.TrimSpace(cmd.Example),
			FormSchema:  buildCommandFormSchemaLocked(cmd, info.Name),
		})
	})
	sort.Slice(commands, func(i, j int) bool {
		return commands[i].Name < commands[j].Name
	})
	return commands
}

// BuildCommandFormSchema constructs a Draft 2020-12 JSON Schema decorated with
// x-kvx-form (argStyle: "flags") describing all visible flags on cmd.
func BuildCommandFormSchema(cmd *cobra.Command) (map[string]any, error) {
	if cmd == nil {
		return nil, errors.New("command cannot be nil")
	}
	cobraMu.Lock()
	defer cobraMu.Unlock()
	return buildCommandFormSchemaLocked(cmd, cmd.CommandPath()), nil
}

// BuildCommandFormSchemaJSON marshals BuildCommandFormSchema to JSON bytes for
// direct consumption by kvx.RunForm or kvx.FormSnapshot.
func BuildCommandFormSchemaJSON(cmd *cobra.Command) ([]byte, error) {
	doc, err := BuildCommandFormSchema(cmd)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling command form schema: %w", err)
	}
	return raw, nil
}

func visitCommandFlagsLocked(cmd *cobra.Command, fn func(f *pflag.Flag)) {
	if cmd == nil {
		return
	}
	seen := make(map[string]bool)
	visit := func(f *pflag.Flag) {
		if f == nil || f.Hidden || f.Name == "help" || seen[f.Name] {
			return
		}
		seen[f.Name] = true
		fn(f)
	}
	cmd.Flags().VisitAll(visit)
	cmd.PersistentFlags().VisitAll(visit)
	for parent := cmd.Parent(); parent != nil; parent = parent.Parent() {
		parent.PersistentFlags().VisitAll(visit)
	}
}

func buildCommandFormSchemaLocked(cmd *cobra.Command, commandPath string) map[string]any {
	properties := make(map[string]any)
	var requiredNames []string
	var optionalNames []string

	visitCommandFlagsLocked(cmd, func(f *pflag.Flag) {
		prop := flagToSchemaProperty(f, commandPath)
		properties[f.Name] = prop

		isRequired := false
		if f.Annotations != nil {
			if _, ok := f.Annotations[cobra.BashCompOneRequiredFlag]; ok {
				isRequired = true
			}
		}
		if isRequired {
			requiredNames = append(requiredNames, f.Name)
		} else {
			optionalNames = append(optionalNames, f.Name)
		}
	})

	sort.Strings(requiredNames)
	sort.Strings(optionalNames)
	fieldOrder := make([]any, 0, len(requiredNames)+len(optionalNames))
	for _, n := range requiredNames {
		fieldOrder = append(fieldOrder, n)
	}
	for _, n := range optionalNames {
		fieldOrder = append(fieldOrder, n)
	}

	cleanPath := provdetail.SanitizeCommandText(commandPath)
	formExt := map[string]any{
		"title":         cleanPath,
		"target":        cleanPath,
		"commandPrefix": cleanPath,
		"argStyle":      commandFormArgStyle,
		"actionLabel":   commandFormActionLabel,
	}
	if short := strings.TrimSpace(provdetail.SanitizeInlineText(cmd.Short)); short != "" {
		formExt["description"] = short
	}
	if len(fieldOrder) > 0 {
		formExt["fieldOrder"] = fieldOrder
	}

	doc := map[string]any{
		"$schema":    commandFormSchemaDraftURI,
		"type":       "object",
		"title":      cleanPath,
		"properties": properties,
		"x-kvx-form": formExt,
	}
	if short := strings.TrimSpace(provdetail.SanitizeInlineText(cmd.Short)); short != "" {
		doc["description"] = short
	}
	if len(requiredNames) > 0 {
		reqAny := make([]any, len(requiredNames))
		for i, n := range requiredNames {
			reqAny[i] = n
		}
		doc["required"] = reqAny
	}
	return doc
}

func isSensitiveCLIFlag(flagName, commandPath string) bool {
	lowerFlag := strings.ToLower(strings.TrimSpace(flagName))
	for _, tok := range sensitiveFlagTokens {
		if strings.Contains(lowerFlag, tok) {
			return true
		}
	}
	// Commands under "secrets set" take secret plaintext via --value.
	lowerPath := strings.ToLower(strings.TrimSpace(commandPath))
	if lowerFlag == "value" && strings.Contains(lowerPath, "secrets") && strings.HasSuffix(lowerPath, " set") {
		return true
	}
	return false
}

func flagToSchemaProperty(f *pflag.Flag, commandPath string) map[string]any {
	prop := map[string]any{}
	if desc := strings.TrimSpace(provdetail.SanitizeInlineText(f.Usage)); desc != "" {
		prop["description"] = desc
	}

	sensitive := isSensitiveCLIFlag(f.Name, commandPath)
	flagType := strings.ToLower(strings.TrimSpace(f.Value.Type()))
	switch {
	case flagType == "bool":
		prop["type"] = "boolean"
		if !sensitive {
			if b, err := strconv.ParseBool(f.DefValue); err == nil {
				prop["default"] = b
			}
		}
	case strings.HasPrefix(flagType, "int") || strings.HasPrefix(flagType, "uint") || flagType == "count":
		prop["type"] = "integer"
		if !sensitive {
			if i, err := strconv.ParseInt(f.DefValue, 10, 64); err == nil {
				prop["default"] = i
			}
		}
	case strings.HasPrefix(flagType, "float"):
		prop["type"] = "number"
		if !sensitive {
			if fv, err := strconv.ParseFloat(f.DefValue, 64); err == nil {
				prop["default"] = fv
			}
		}
	case strings.HasSuffix(flagType, "array"):
		prop["type"] = "array"
		prop["items"] = map[string]any{"type": "string"}
		prop["x-flag-type"] = flagType
		if !sensitive {
			if defs := parseFlagSliceDefault(f.DefValue); len(defs) > 0 {
				prop["default"] = defs
			}
		}
	case strings.HasSuffix(flagType, "slice"):
		prop["type"] = "array"
		prop["items"] = map[string]any{"type": "string"}
		prop["x-flag-type"] = flagType
		if !sensitive {
			if defs := parseFlagSliceDefault(f.DefValue); len(defs) > 0 {
				prop["default"] = defs
			}
		}
	default:
		prop["type"] = "string"
		if !sensitive && f.DefValue != "" {
			prop["default"] = f.DefValue
		}
	}

	if sensitive {
		prop["writeOnly"] = true
		prop["format"] = "password"
	}

	return prop
}

func parseFlagSliceDefault(raw string) []any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil
	}
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	if strings.TrimSpace(trimmed) == "" {
		return nil
	}
	parts := strings.Split(trimmed, ",")
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// commandFlagMeta is an immutable snapshot of a single visible CLI flag used to
// format submitted form values into a shell-safe command without touching Cobra
// concurrently from TUI event loops.
type commandFlagMeta struct {
	Name      string
	FlagType  string
	DefValue  string
	Sensitive bool
	Required  bool
}

// CommandFormFormatter formats submitted x-kvx-form values into a shell-safe
// CLI command string while respecting pflag collection semantics (emitting
// repeated --flag occurrences for StringArray flags instead of comma-joining)
// and masking sensitive flags.
type CommandFormFormatter struct {
	commandPath string
	ordered     []commandFlagMeta
	byName      map[string]commandFlagMeta
}

// BuildCommandFormFormatter snapshots cmd's visible flags (local, persistent,
// and inherited persistent flags) under cmdinfo's Cobra mutex.
func BuildCommandFormFormatter(cmd *cobra.Command) *CommandFormFormatter {
	if cmd == nil {
		return nil
	}
	cobraMu.Lock()
	defer cobraMu.Unlock()

	commandPath := provdetail.SanitizeCommandText(cmd.CommandPath())
	var required, optional []commandFlagMeta
	byName := make(map[string]commandFlagMeta)

	visitCommandFlagsLocked(cmd, func(f *pflag.Flag) {
		isRequired := false
		if f.Annotations != nil {
			if _, ok := f.Annotations[cobra.BashCompOneRequiredFlag]; ok {
				isRequired = true
			}
		}
		meta := commandFlagMeta{
			Name:      f.Name,
			FlagType:  strings.ToLower(strings.TrimSpace(f.Value.Type())),
			DefValue:  f.DefValue,
			Sensitive: isSensitiveCLIFlag(f.Name, commandPath),
			Required:  isRequired,
		}
		byName[f.Name] = meta
		if isRequired {
			required = append(required, meta)
		} else {
			optional = append(optional, meta)
		}
	})

	sort.Slice(required, func(i, j int) bool { return required[i].Name < required[j].Name })
	sort.Slice(optional, func(i, j int) bool { return optional[i].Name < optional[j].Name })
	ordered := make([]commandFlagMeta, 0, len(required)+len(optional))
	ordered = append(ordered, required...)
	ordered = append(ordered, optional...)

	return &CommandFormFormatter{
		commandPath: commandPath,
		ordered:     ordered,
		byName:      byName,
	}
}

// FormatCommandFromFormValues formats submitted form values for cmd into a
// copy-pastable CLI invocation with repeated flags for StringArray flags and
// masked placeholders for sensitive flags.
func FormatCommandFromFormValues(cmd *cobra.Command, values map[string]any) string {
	f := BuildCommandFormFormatter(cmd)
	if f == nil {
		return ""
	}
	return f.FormatCommand(values)
}

// FormatCommand formats submitted form values into a shell-safe command string
// using the auto-detected shell dialect.
func (f *CommandFormFormatter) FormatCommand(values map[string]any) string {
	return f.FormatCommandWithDialect(values, shellquote.DialectAuto)
}

// FormatCommandWithDialect formats submitted form values into a shell-safe
// command string targeting dialect.
func (f *CommandFormFormatter) FormatCommandWithDialect(values map[string]any, dialect shellquote.Dialect) string {
	if f == nil {
		return ""
	}
	tokens := []string{f.commandPath}

	for _, meta := range f.ordered {
		val, exists := values[meta.Name]
		if !exists || val == nil {
			continue
		}
		tokens = appendFormattedFlagTokens(tokens, meta, val, dialect)
	}

	return strings.Join(tokens, " ")
}

func appendFormattedFlagTokens(tokens []string, meta commandFlagMeta, val any, dialect shellquote.Dialect) []string {
	flagToken := "--" + provdetail.SanitizeInlineText(meta.Name)

	if meta.Sensitive {
		if isEmptyFormValue(val) {
			return tokens
		}
		return append(tokens, flagToken, quoteFlagArg(maskedSecretPlaceholder, dialect))
	}

	switch {
	case meta.FlagType == "bool":
		b, ok := val.(bool)
		if !ok {
			return tokens
		}
		defBool, _ := strconv.ParseBool(meta.DefValue)
		if b == defBool {
			return tokens
		}
		if b {
			return append(tokens, flagToken)
		}
		return append(tokens, flagToken+"=false")

	case strings.HasSuffix(meta.FlagType, "array"):
		elems := coerceStringSlice(val)
		if len(elems) == 0 || slicesEqualDefault(elems, meta.DefValue) {
			return tokens
		}
		for _, elem := range elems {
			tokens = append(tokens, flagToken, quoteFlagArg(elem, dialect))
		}
		return tokens

	case strings.HasSuffix(meta.FlagType, "slice"):
		elems := coerceStringSlice(val)
		if len(elems) == 0 || slicesEqualDefault(elems, meta.DefValue) {
			return tokens
		}
		return append(tokens, flagToken, quoteFlagArg(strings.Join(elems, ","), dialect))

	default:
		s := formatFormScalar(val)
		if s == "" || s == meta.DefValue {
			return tokens
		}
		return append(tokens, flagToken, quoteFlagArg(s, dialect))
	}
}

func isEmptyFormValue(val any) bool {
	switch v := val.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []string:
		return len(v) == 0
	case []any:
		return len(v) == 0
	default:
		return false
	}
}

func coerceStringSlice(val any) []string {
	switch v := val.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if cleaned := shellquote.StripControlRunes(s); cleaned != "" {
				out = append(out, cleaned)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := shellquote.StripControlRunes(formatFormScalar(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if cleaned := shellquote.StripControlRunes(v); cleaned != "" {
			return []string{cleaned}
		}
		return nil
	default:
		return nil
	}
}

func slicesEqualDefault(elems []string, defRaw string) bool {
	defs := parseFlagSliceDefault(defRaw)
	if len(elems) != len(defs) {
		return false
	}
	for i, d := range defs {
		if elems[i] != fmt.Sprintf("%v", d) {
			return false
		}
	}
	return true
}

func formatFormScalar(val any) string {
	switch v := val.(type) {
	case string:
		return shellquote.StripControlRunes(v)
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(v), 'f', -1, 64)
	case json.Number:
		return v.String()
	default:
		return shellquote.StripControlRunes(fmt.Sprintf("%v", v))
	}
}

func quoteFlagArg(s string, dialect shellquote.Dialect) string {
	return shellquote.QuoteWithDialect(shellquote.StripControlRunes(s), dialect)
}
