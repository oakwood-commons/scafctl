// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/call"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// actionCallPlan holds the resolved provider name, inputs, and de-duplication
// metadata for an action that invokes a reusable call definition.
type actionCallPlan struct {
	// ProviderName is the definition's provider.
	ProviderName string
	// Inputs are the definition's inputs resolved with the args namespace in scope.
	Inputs map[string]any
	// ResolverData is the resolver data enriched with the args namespace. It is
	// installed as the provider resolver context so providers that evaluate
	// against it (e.g. cel) can read _.args.* just like resolver call sites.
	ResolverData map[string]any
	// DedupKey is the canonical de-duplication key (empty when dedup is disabled).
	DedupKey string
	// Dedup indicates whether the definition opted into de-duplication.
	Dedup bool
}

// expandActionCall resolves a call-based action's arguments, binds them against
// the referenced definition, exposes them under the args namespace, and resolves
// the definition's inputs. It returns the effective provider and inputs to run.
func (e *Executor) expandActionCall(ctx context.Context, action *ExpandedAction, aliasMap map[string]string) (*actionCallPlan, error) {
	return e.expandActionCallWithMode(ctx, action, aliasMap, false)
}

func (e *Executor) expandActionCallWithMode(
	ctx context.Context,
	action *ExpandedAction,
	aliasMap map[string]string,
	forFingerprint bool,
) (*actionCallPlan, error) {
	def, ok := e.calls[action.Call]
	if !ok || def == nil {
		return nil, fmt.Errorf("call %q not found", action.Call)
	}

	additionalVars := e.buildAdditionalVarsWithContext(ctx, aliasMap)

	var iterCtx *spec.IterationContext
	if action.ForEachMetadata != nil && action.ForEach != nil {
		iterCtx = &spec.IterationContext{
			Item:       action.ForEachMetadata.Item,
			Index:      action.ForEachMetadata.Index,
			ItemAlias:  action.ForEach.Item,
			IndexAlias: action.ForEach.Index,
		}
	}

	// Resolve each call-site argument in the action's context (resolver data plus
	// the __actions namespace for args that read prior action results).
	resolvedArgs := make(map[string]any, len(action.Args))
	for name, vr := range action.Args {
		if vr == nil {
			return nil, fmt.Errorf("call %q: argument %q has no value (nil)", action.Call, name)
		}
		v, err := e.resolveArgRef(ctx, vr, additionalVars, iterCtx)
		if err != nil {
			return nil, fmt.Errorf("call %q: failed to resolve argument %q: %w", action.Call, name, err)
		}
		resolvedArgs[name] = v
	}

	bound, err := call.BindArgs(action.Call, def, resolvedArgs)
	if err != nil {
		return nil, err
	}

	// Expose bound arguments under the args namespace and resolve definition inputs.
	enriched := call.ExpandData(e.resolverData, bound)
	inputs := make(map[string]any, len(def.Inputs))
	for name, vr := range def.Inputs {
		if vr == nil {
			return nil, fmt.Errorf("call %q: definition input %q has no value (nil)", action.Call, name)
		}
		resolved, err := vr.ResolveWithIterationContext(ctx, enriched, nil, iterCtx)
		if err != nil {
			return nil, fmt.Errorf("call %q: failed to resolve definition input %q: %w", action.Call, name, err)
		}
		inputs[name] = resolved
	}

	// Merge workflow.env < call.inputs.env < action.inputs.env when eligible.
	actEnvVal, hasActEnvOverride, err := e.resolveCallActionEnvOverride(ctx, action, additionalVars, iterCtx)
	if err != nil {
		return nil, err
	}
	resolvedActEnv := actEnvVal

	wfEnvSrc := action.WorkflowEnv
	if len(wfEnvSrc) > 0 {
		wfEnv, wfErr := e.resolveWorkflowEnvForAction(ctx, action, forFingerprint)
		if wfErr != nil {
			return nil, wfErr
		}
		callEnv, hasCallEnv := inputs["env"]
		mergedEnv := MergeEnvMap(wfEnv, hasCallEnv, callEnv)
		if hasActEnvOverride {
			if baseMap, isMap := mergedEnv.(map[string]any); isMap {
				mergedEnv = MergeEnvMap(baseMap, true, actEnvVal)
			} else {
				mergedEnv = actEnvVal
			}
		}
		inputs["env"] = mergedEnv
	} else if hasActEnvOverride {
		callEnv, hasCallEnv := inputs["env"]
		if callMap, isMap := callEnv.(map[string]any); hasCallEnv && isMap {
			inputs["env"] = MergeEnvMap(callMap, true, actEnvVal)
		} else {
			inputs["env"] = actEnvVal
		}
	}

	plan := &actionCallPlan{
		ProviderName: def.Provider,
		Inputs:       inputs,
		ResolverData: enriched,
	}
	if def.Dedup {
		key, keyErr := call.DedupKey(action.Call, bound)
		if keyErr == nil {
			if hasActEnvOverride {
				if envBytes, envErr := json.Marshal(resolvedActEnv); envErr == nil {
					plan.Dedup = true
					plan.DedupKey = key + "\x00env:" + string(envBytes)
				}
			} else {
				plan.Dedup = true
				plan.DedupKey = key
			}
		}
	}
	return plan, nil
}

// resolveArgRef resolves a single call-site argument ValueRef. Arguments that
// reference the __actions namespace, aliases, or credentials are evaluated
// against the merged action data and iteration context.
func (e *Executor) resolveArgRef(ctx context.Context, vr *spec.ValueRef, additionalVars map[string]any, iterCtx *spec.IterationContext) (any, error) {
	return evaluateValueRefWithActionVars(ctx, vr, e.resolverData, additionalVars, iterCtx)
}

func (e *Executor) resolveCallActionEnvOverride(
	ctx context.Context,
	action *ExpandedAction,
	additionalVars map[string]any,
	iterCtx *spec.IterationContext,
) (any, bool, error) {
	if action == nil || action.Action == nil || action.Inputs == nil {
		return nil, false, nil
	}
	actEnvVR, ok := action.Inputs["env"]
	if !ok || actEnvVR == nil {
		return nil, false, nil
	}
	if action.MaterializedInputs != nil {
		if matVal, hasMat := action.MaterializedInputs["env"]; hasMat {
			return cloneEnvOverrideValue(matVal), true, nil
		}
	}
	val, err := evaluateValueRefWithActionVars(ctx, actEnvVR, e.resolverData, additionalVars, iterCtx)
	if err != nil {
		return nil, false, fmt.Errorf("failed to resolve input \"env\": %w", err)
	}
	return val, true, nil
}
