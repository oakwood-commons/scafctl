// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"fmt"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func isInactiveCommand(cmd *cobra.Command) bool {
	if cmd == nil {
		return true
	}
	if cmd.Hidden || cmd.Deprecated != "" {
		return true
	}
	if cmd.Annotations != nil && cmd.Annotations[cmdinfo.DeprecationAnnotationKey] != "" {
		return true
	}
	return false
}

func binaryNameLeakViolations(root *cobra.Command, binaryName string) []string {
	var violations []string

	checkField := func(cmdPath, fieldName, value string) {
		lower := strings.ToLower(cmdutil.StripFormatFixedTokens(value))
		if binaryName != "" && !strings.EqualFold(binaryName, settings.CliBinaryName) {
			lowerBin := strings.ToLower(binaryName)
			if strings.Contains(lowerBin, settings.CliBinaryName) {
				if doubled := strings.ReplaceAll(lowerBin, settings.CliBinaryName, lowerBin); doubled != lowerBin && strings.Contains(lower, doubled) {
					violations = append(violations, fmt.Sprintf(
						"command %q %s contains doubled binary name %q",
						cmdPath, fieldName, doubled,
					))
				}
				lower = strings.ReplaceAll(lower, lowerBin, "")
			}
			if envPrefix := strings.ToLower(settings.SafeEnvPrefix(binaryName)); strings.Contains(envPrefix, settings.CliBinaryName) {
				lower = strings.ReplaceAll(lower, envPrefix, "")
			}
		}
		if strings.Contains(lower, settings.CliBinaryName) {
			violations = append(violations, fmt.Sprintf(
				"command %q %s contains literal %q",
				cmdPath, fieldName, settings.CliBinaryName,
			))
		}
	}

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if isInactiveCommand(cmd) {
			return
		}
		// Skip Cobra's built-in help/completion commands if present.
		if cmd.HasParent() && (cmd.Name() == "help" || cmd.Name() == "completion") {
			return
		}

		cmdPath := cmd.CommandPath()
		checkField(cmdPath, "Use", cmd.Use)
		checkField(cmdPath, "Short", cmd.Short)
		checkField(cmdPath, "Long", cmd.Long)
		checkField(cmdPath, "Example", cmd.Example)

		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(root)
	return violations
}

func TestRoot_CustomBinaryName_NoHelpLeaks(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})

	for _, binName := range []string{"mycli", "ctl", "scaf", "myscafctl"} {
		t.Run(binName, func(t *testing.T) {
			rootCmd, cleanup := Root(&RootOptions{
				BinaryName: binName,
			})
			defer cleanup()
			require.NotNil(t, rootCmd)

			violations := binaryNameLeakViolations(rootCmd, binName)
			assert.Empty(t, violations, "literal %q leaks found in active commands:\n%s",
				settings.CliBinaryName, strings.Join(violations, "\n"))

			lockUpdate, _, err := rootCmd.Find([]string{"lock", "update"})
			require.NoError(t, err)
			assert.Contains(t, lockUpdate.Long, ".scafctl/vendor/", "format-fixed vendor directory path must be preserved")
			assert.Contains(t, lockUpdate.Long, binName+" lock update")

			explainCmd, _, err := rootCmd.Find([]string{"explain"})
			require.NoError(t, err)
			assert.Contains(t, explainCmd.Long, binName+" explain")
		})
	}
}
