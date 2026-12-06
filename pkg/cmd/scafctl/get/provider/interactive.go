// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// launchInteractiveProviderForm resolves a live provider instance (checking the
// built-in registry first and falling back to a policy-checked plugin instance
// for cached official or local providers), runs the interactive form, and
// guarantees any spawned plugin clients are terminated before returning.
func (o *Options) launchInteractiveProviderForm(ctx context.Context, desc *provider.Descriptor) error {
	w := writer.FromContext(ctx)
	prov, cleanup, err := o.resolveInteractiveProvider(ctx, desc.Name)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, providerPolicyOrGeneralExitCode(err))
	}
	return o.runInteractiveProviderForm(ctx, desc, prov)
}

func (o *Options) resolveInteractiveProvider(ctx context.Context, name string) (provider.Provider, func(), error) {
	if prov, ok := o.getRegistry(ctx).Get(name); ok && prov != nil {
		return prov, nil, nil
	}
	if o.resolvePluginProvider != nil {
		return o.resolvePluginProvider(ctx, name)
	}

	pluginReg := provider.NewRegistry()
	res, err := prepare.ResolveProviderPlugin(ctx, prepare.ResolveProviderRequest{
		Name:       name,
		BinaryName: o.BinaryName,
		Registry:   pluginReg,
	})
	if err != nil {
		if isProviderPolicyError(err) {
			return nil, nil, err
		}
		if errors.Is(err, catalog.ErrArtifactNotFound) &&
			!errors.Is(err, catalog.ErrCatalogUnreachable) &&
			!errors.Is(err, catalog.ErrCredentialsRejected) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if res == nil {
		return nil, nil, nil
	}
	cleanup := func() {
		plugin.KillAll(res.Clients)
	}
	prov, ok := pluginReg.Get(name)
	if !ok {
		cleanup()
		return nil, nil, nil
	}
	return prov, cleanup, nil
}

// runInteractiveProviderForm opens kvx's x-kvx-form TUI for a named provider
// (optionally scoped to --operation), enforcing runtime provider policy,
// supporting dry-run preview (Alt+d), clipboard copy (y), and executing via
// provider.Execute after alt-screen exit on submit (Ctrl+s).
func (o *Options) runInteractiveProviderForm(ctx context.Context, desc *provider.Descriptor, prov provider.Provider) error {
	w := writer.FromContext(ctx)

	runtimePolicy, policyErr := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), official.RegistryFromContext(ctx))
	if policyErr != nil {
		if w != nil {
			w.Errorf("%v", policyErr)
		}
		return exitcode.WithCode(policyErr, exitcode.ConfigError)
	}
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() && prov != nil {
		if err := runtimePolicy.CheckProviderInstance(prov); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
	}

	schemaJSON, initialValues, err := provdetail.BuildProviderFormSchema(desc, o.BinaryName, o.Operation)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	_, parsedDS, _ := tui.ParseSchemaWithDisplay(schemaJSON)
	var formCfg *kvx.FormDisplayConfig
	if parsedDS != nil {
		formCfg = parsedDS.Form
	}

	previewFn := buildProviderPreviewFunc(ctx, desc, formCfg, o.Operation)

	var inReader io.Reader
	outWriter := io.Discard
	if o.IOStreams != nil {
		inReader = o.IOStreams.In
		if o.IOStreams.Out != nil {
			outWriter = o.IOStreams.Out
		}
	}

	noColor := o.CliParams != nil && o.CliParams.NoColor
	res, err := kvx.RunForm(initialValues, schemaJSON,
		kvx.WithContext(ctx),
		kvx.WithWriter(w),
		kvx.WithIO(inReader, outWriter),
		kvx.WithNoColor(noColor),
		kvx.WithAppName(o.BinaryName+" get provider "+desc.Name),
		kvx.WithOnFormPreview(previewFn),
	)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	if res == nil || !res.Submitted {
		return nil
	}

	return o.executeSubmittedProvider(ctx, w, desc, prov, formCfg, res)
}

func buildProviderPreviewFunc(
	ctx context.Context,
	desc *provider.Descriptor,
	formCfg *kvx.FormDisplayConfig,
	defaultOperation string,
) kvx.FormPreviewFunc {
	return func(values map[string]any) (any, error) {
		rawSecrets := collectProviderSensitiveValues(desc, formCfg, values, nil)
		decoded, err := provdetail.DecodeStructuredFormInputs(desc, defaultOperation, values)
		if err != nil {
			return nil, redact.DisplayError(err, rawSecrets, redact.FromContext(ctx))
		}
		sensitiveVals := collectProviderSensitiveValues(desc, formCfg, values, decoded)

		redacted := decoded
		if formCfg != nil {
			redacted = kvx.RedactFormSecrets(formCfg, decoded)
		}
		if masked, ok := redact.DisplayAny(redacted, sensitiveVals, redact.FromContext(ctx)).(map[string]any); ok {
			redacted = masked
		}

		capability, err := resolveInteractiveProviderCapability(desc, decoded, defaultOperation)
		if err != nil {
			return nil, redact.DisplayError(err, sensitiveVals, redact.FromContext(ctx))
		}

		previewCtx := spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
		previewCtx = provider.WithExecutionMode(previewCtx, capability)

		wouldDo := desc.DescribeWhatIf(previewCtx, redacted)
		if safeWhatIf, ok := redact.DisplayAny(wouldDo, sensitiveVals, redact.FromContext(ctx)).(string); ok {
			wouldDo = safeWhatIf
		}

		payload := map[string]any{
			"provider":   desc.Name,
			"capability": string(capability),
			"inputs":     redacted,
			"wouldDo":    wouldDo,
		}
		if opName := effectiveOperation(decoded, defaultOperation); opName != "" {
			payload["operation"] = opName
		}
		return payload, nil
	}
}

func (o *Options) executeSubmittedProvider(
	ctx context.Context,
	w *writer.Writer,
	desc *provider.Descriptor,
	prov provider.Provider,
	formCfg *kvx.FormDisplayConfig,
	res *kvx.FormResult,
) error {
	// If no live provider instance is loaded (e.g. uncached catalog descriptor),
	// emit the constructed invocation command (kvx already masks writeOnly secrets).
	if prov == nil {
		if w != nil && res.Command != "" {
			w.Plainln(res.Command)
		}
		return nil
	}

	runtimePolicy, policyErr := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), official.RegistryFromContext(ctx))
	if policyErr != nil {
		if w != nil {
			w.Errorf("%v", policyErr)
		}
		return exitcode.WithCode(policyErr, exitcode.ConfigError)
	}
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if err := runtimePolicy.CheckProviderInstance(prov); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
	}

	rawSecrets := collectProviderSensitiveValues(desc, formCfg, res.Values, nil)
	inputs, decodeErr := provdetail.DecodeStructuredFormInputs(desc, o.Operation, res.Values)
	if decodeErr != nil {
		decodeErr = redact.DisplayError(decodeErr, rawSecrets, redact.FromContext(ctx))
		if w != nil {
			w.Errorf("%v", decodeErr)
		}
		return exitcode.WithCode(decodeErr, exitcode.InvalidInput)
	}
	sensitiveVals := collectProviderSensitiveValues(desc, formCfg, res.Values, inputs)

	capability, capErr := resolveInteractiveProviderCapability(desc, inputs, o.Operation)
	if capErr != nil {
		capErr = redact.DisplayError(capErr, sensitiveVals, redact.FromContext(ctx))
		if w != nil {
			w.Errorf("%v", capErr)
		}
		return exitcode.WithCode(capErr, exitcode.InvalidInput)
	}

	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}
	tracker.TrackDisplayValues(sensitiveVals)

	execCtx := provider.WithExecutionMode(ctx, capability)
	if desc.Name == solutionprovider.ProviderName {
		var solCleanup func()
		execCtx, solCleanup = prepare.AttachSolutionProviderContext(execCtx, prepare.SolutionProviderContextConfig{
			Registry:      o.getRegistry(ctx),
			RuntimePolicy: runtimePolicy,
			PluginConfig: &plugin.ProviderConfig{
				BinaryName: o.BinaryName,
			},
		})
		defer solCleanup()
	}
	if o.IOStreams != nil {
		outW := redact.NewStreamWriterWithValues(o.IOStreams.Out, tracker, sensitiveVals)
		errW := redact.NewStreamWriterWithValues(o.IOStreams.ErrOut, tracker, sensitiveVals)
		defer func() {
			_ = outW.Flush()
			_ = errW.Flush()
		}()
		execCtx = provider.WithIOStreams(execCtx, &provider.IOStreams{
			Out:    outW,
			ErrOut: errW,
		})
	}

	execRes, execErr := provider.Execute(execCtx, prov, inputs)
	if execErr != nil {
		execErr = redact.DisplayError(execErr, sensitiveVals, tracker)
		if w != nil {
			w.Errorf("provider %q execution failed: %v", desc.Name, execErr)
		}
		return exitcode.WithCode(execErr, providerPolicyOrGeneralExitCode(execErr))
	}
	if execRes == nil {
		return nil
	}

	noColor := o.CliParams != nil && o.CliParams.NoColor
	safeData := redact.DisplayAny(execRes.Output.Data, sensitiveVals, tracker)
	kvxOpts := kvx.NewOutputOptions(o.IOStreams)
	kvxOpts.Ctx = execCtx
	kvxOpts.NoColor = noColor
	kvxOpts.AppName = o.BinaryName + " run provider " + desc.Name
	return kvxOpts.Write(safeData)
}

func collectProviderSensitiveValues(
	desc *provider.Descriptor,
	formCfg *kvx.FormDisplayConfig,
	rawValues, decodedValues map[string]any,
) []any {
	secretKeys := make(map[string]bool)
	if formCfg != nil {
		for _, f := range formCfg.Fields {
			if f.IsSecret() {
				secretKeys[strings.ToLower(f.Name)] = true
			}
		}
	}
	if desc != nil {
		for _, f := range desc.SensitiveFields {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				secretKeys[strings.ToLower(trimmed)] = true
			}
		}
	}
	if len(secretKeys) == 0 {
		return nil
	}

	var vals []any
	for _, m := range []map[string]any{rawValues, decodedValues} {
		for k, v := range m {
			if v == nil {
				continue
			}
			if secretKeys[strings.ToLower(k)] {
				vals = append(vals, v)
			}
		}
	}
	return vals
}

func isProviderPolicyError(err error) bool {
	return errors.Is(err, solutionprovider.ErrProviderPolicy) ||
		errors.Is(err, plugin.ErrPluginDenied) ||
		errors.Is(err, plugin.ErrPluginNotAllowed) ||
		errors.Is(err, plugin.ErrExternalDisabled)
}

func providerPolicyOrGeneralExitCode(err error) int {
	if isProviderPolicyError(err) {
		return exitcode.ConfigError
	}
	return exitcode.GeneralError
}

func effectiveOperation(values map[string]any, fallback string) string {
	if op, ok := values["operation"].(string); ok && op != "" {
		return op
	}
	return fallback
}

// resolveInteractiveProviderCapability picks the execution capability for a
// provider form preview/run, escalating to CapabilityAction for write operations
// or operations whose declared capabilities exclude the provider's first capability.
func resolveInteractiveProviderCapability(desc *provider.Descriptor, inputs map[string]any, defaultOperation string) (provider.Capability, error) {
	if desc == nil || len(desc.Capabilities) == 0 {
		return "", fmt.Errorf("provider declares no capabilities")
	}

	opName := effectiveOperation(inputs, defaultOperation)
	if opName != "" {
		if desc.IsWriteOperation(opName) && slices.Contains(desc.Capabilities, provider.CapabilityAction) {
			return provider.CapabilityAction, nil
		}
		if op := desc.GetOperation(opName); op != nil && len(op.Capabilities) > 0 {
			if !slices.Contains(op.Capabilities, desc.Capabilities[0]) {
				for _, c := range op.Capabilities {
					if slices.Contains(desc.Capabilities, c) {
						return c, nil
					}
				}
			}
		}
	}

	return desc.Capabilities[0], nil
}
