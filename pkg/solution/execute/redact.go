// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"context"
	"errors"
	"reflect"

	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

const maxEnvelopeWalkDepth = 32

// EnsureRedactionTracker retrieves the active redact.Tracker from ctx or
// attaches a new one, then registers sensitiveValues with it for display and
// stream redaction.
func EnsureRedactionTracker(ctx context.Context, sensitiveValues []any) (context.Context, *redact.Tracker) {
	tracker := redact.FromContext(ctx)
	if tracker == nil {
		tracker = redact.NewTracker()
		ctx = redact.WithTracker(ctx, tracker)
	}
	tracker.TrackDisplayValues(sensitiveValues)
	return ctx, tracker
}

// CollectSensitiveResolverValues extracts non-nil resolved values for every
// resolver marked sensitive: true in sol or CredentialBacked in resCtx.
func CollectSensitiveResolverValues(sol *solution.Solution, resCtx *resolver.Context, resData map[string]any) []any {
	names := SensitiveResolverNames(sol, resCtx)
	if len(names) == 0 {
		return nil
	}
	vals := make([]any, 0, len(names))
	for name := range names {
		if resCtx != nil {
			if r, ok := resCtx.GetResult(name); ok && r != nil && r.Value != nil {
				vals = append(vals, r.Value)
				continue
			}
		}
		if resData != nil {
			if v, ok := resData[name]; ok && v != nil {
				vals = append(vals, v)
			}
		}
	}
	return vals
}

// RedactExecutionError scrubs extraSensitive, tracker secrets, and any
// sensitive resolver values present in a partial ResolverExecutionError before
// returning err for display.
func RedactExecutionError(
	err error,
	sol *solution.Solution,
	extraSensitive []any,
	tracker *redact.Tracker,
) error {
	if err == nil {
		return nil
	}
	sensitiveVals := make([]any, 0, len(extraSensitive))
	sensitiveVals = append(sensitiveVals, extraSensitive...)
	var resExecErr *ResolverExecutionError
	if errors.As(err, &resExecErr) && resExecErr != nil && resExecErr.PartialResult != nil {
		sensitiveVals = append(sensitiveVals, CollectSensitiveResolverValues(sol, resExecErr.PartialResult.Context, resExecErr.PartialResult.Data)...)
	}
	return redact.DisplayError(err, sensitiveVals, tracker)
}

// RedactDisplayValue returns a redacted copy of data with sensitiveValues and
// ctxTracker secrets masked by redact.RedactedPlaceholder. When data is a
// solution/action envelope (map containing "status" plus "actions" or
// "diagnostics"), envelope metadata fields (status, startTime, endTime,
// duration, provider*, skipReason, diagnostic resolver/phase, and declared
// resolver names) are preserved so short or 4-digit PINs cannot corrupt
// timestamps, metadata, or schema keys.
func RedactDisplayValue(data any, sensitiveValues []any, ctxTracker *redact.Tracker) any {
	if data == nil {
		return nil
	}
	sensitiveTracker := redact.NewDisplayTracker(sensitiveValues)
	redactString := func(s string) string {
		if masked, ok := redact.MaskValues(s, sensitiveValues).(string); ok {
			s = masked
		}
		if ctxTracker != nil {
			s = ctxTracker.RedactString(s)
		}
		if sensitiveTracker != nil {
			s = sensitiveTracker.RedactString(s)
		}
		return s
	}
	redactPayload := func(v any) any {
		out := scrubDiagnosticsDepth(v, redactString, 0)
		out = redact.MaskValues(out, sensitiveValues)
		if ctxTracker != nil {
			out = ctxTracker.RedactAny(out)
		}
		if sensitiveTracker != nil {
			out = sensitiveTracker.RedactAny(out)
		}
		return out
	}

	m, isMap := data.(map[string]any)
	if !isMap {
		return redactPayload(data)
	}
	_, hasActions := m["actions"].(map[string]any)
	_, hasDiagnostics := m[DiagnosticsFieldKey]
	_, hasStatus := m["status"].(string)
	if (!hasActions && !hasDiagnostics) || !hasStatus {
		return redactPayload(data)
	}

	return redactActionEnvelopeMap(m, redactString, redactPayload)
}

func scrubDiagnosticsDepth(v any, redactString func(string) string, depth int) any {
	if v == nil || depth > maxEnvelopeWalkDepth {
		return v
	}
	switch typed := v.(type) {
	case ResolverDiagnostic:
		typed.Message = redactString(typed.Message)
		return typed
	case []ResolverDiagnostic:
		out := make([]ResolverDiagnostic, len(typed))
		for i, diag := range typed {
			out[i] = diag
			out[i].Message = redactString(diag.Message)
		}
		return out
	case []any:
		var cloned []any
		for i, elem := range typed {
			scrubbed := scrubDiagnosticsDepth(elem, redactString, depth+1)
			if cloned == nil && !reflect.DeepEqual(scrubbed, elem) {
				cloned = make([]any, len(typed))
				copy(cloned, typed[:i])
			}
			if cloned != nil {
				cloned[i] = scrubbed
			}
		}
		if cloned != nil {
			return cloned
		}
		return typed
	case map[string]any:
		var cloned map[string]any
		for k, elem := range typed {
			scrubbed := scrubDiagnosticsDepth(elem, redactString, depth+1)
			if cloned == nil && !reflect.DeepEqual(scrubbed, elem) {
				cloned = make(map[string]any, len(typed))
				for ck, cv := range typed {
					cloned[ck] = cv
				}
			}
			if cloned != nil {
				cloned[k] = scrubbed
			}
		}
		if cloned != nil {
			return cloned
		}
		return typed
	default:
		return v
	}
}

func redactDiagnosticsField(v any, redactString func(string) string, redactPayload func(any) any) any {
	switch typed := v.(type) {
	case []ResolverDiagnostic:
		out := make([]ResolverDiagnostic, len(typed))
		for i, diag := range typed {
			out[i] = diag
			out[i].Message = redactString(diag.Message)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			m, ok := item.(map[string]any)
			if !ok {
				out[i] = redactPayload(item)
				continue
			}
			mCopy := make(map[string]any, len(m))
			for dk, dv := range m {
				switch dk {
				case "resolver", "phase":
					mCopy[dk] = dv
				case "message":
					if s, sOK := dv.(string); sOK {
						mCopy[dk] = redactString(s)
					} else {
						mCopy[dk] = redactPayload(dv)
					}
				default:
					mCopy[dk] = redactPayload(dv)
				}
			}
			out[i] = mCopy
		}
		return out
	default:
		return redactPayload(v)
	}
}

func redactActionEnvelopeMap(
	envelope map[string]any,
	redactString func(string) string,
	redactPayload func(any) any,
) map[string]any {
	out := make(map[string]any, len(envelope))
	for k, v := range envelope {
		switch k {
		case "status", "startTime", "endTime", "duration", "failedActions", "skippedActions":
			out[k] = v
		case "actions":
			actionsMap, ok := v.(map[string]any)
			if !ok {
				out[k] = v
				continue
			}
			redactedActions := make(map[string]any, len(actionsMap))
			for actName, rawEntry := range actionsMap {
				entryMap, entryOK := rawEntry.(map[string]any)
				if !entryOK {
					redactedActions[actName] = redactPayload(rawEntry)
					continue
				}
				entryCopy := make(map[string]any, len(entryMap))
				for ek, ev := range entryMap {
					switch ek {
					case "status", "provider", "providerVersion", "providerSource", "skipReason":
						entryCopy[ek] = ev
					default:
						entryCopy[ek] = redactPayload(ev)
					}
				}
				redactedActions[actName] = entryCopy
			}
			out[k] = redactedActions
		case DiagnosticsFieldKey:
			out[k] = redactDiagnosticsField(v, redactString, redactPayload)
		case ResolversFieldKey:
			if resMap, ok := v.(map[string]any); ok {
				resCopy := make(map[string]any, len(resMap))
				for rName, rVal := range resMap {
					resCopy[rName] = redactPayload(rVal)
				}
				out[k] = resCopy
			} else {
				out[k] = redactPayload(v)
			}
		case "outputs":
			if outMap, ok := v.(map[string]any); ok {
				outCopy := make(map[string]any, len(outMap))
				for oName, oVal := range outMap {
					outCopy[oName] = redactPayload(oVal)
				}
				out[k] = outCopy
			} else {
				out[k] = redactPayload(v)
			}
		case "__execution":
			out[k] = redactExecutionMetadata(v, redactPayload)
		default:
			out[k] = redactPayload(v)
		}
	}
	return out
}

func redactExecutionMetadata(v any, redactPayload func(any) any) any {
	execMap, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(execMap))
	for k, val := range execMap {
		switch k {
		case "deferredValidation":
			if dvMap, dvOK := val.(map[string]any); dvOK {
				dvCopy := make(map[string]any, len(dvMap))
				for dvk, dvv := range dvMap {
					if dvk == "results" {
						dvCopy[dvk] = redactDeferredValidationResults(dvv, redactPayload)
					} else {
						dvCopy[dvk] = dvv
					}
				}
				out[k] = dvCopy
			} else {
				out[k] = val
			}
		case "resolvers":
			if resMap, resOK := val.(map[string]any); resOK {
				resCopy := make(map[string]any, len(resMap))
				for rName, rVal := range resMap {
					rEntry, rEntryOK := rVal.(map[string]any)
					if !rEntryOK {
						resCopy[rName] = rVal
						continue
					}
					entryCopy := make(map[string]any, len(rEntry))
					for rk, rv := range rEntry {
						if rk == "failedAttempts" {
							entryCopy[rk] = redactFailedAttempts(rv, redactPayload)
						} else {
							entryCopy[rk] = rv
						}
					}
					resCopy[rName] = entryCopy
				}
				out[k] = resCopy
			} else {
				out[k] = val
			}
		default:
			out[k] = val
		}
	}
	return out
}

func redactDeferredValidationResults(v any, redactPayload func(any) any) any {
	results, ok := v.([]map[string]any)
	if !ok {
		return redactPayload(v)
	}
	out := make([]map[string]any, len(results))
	for i, entry := range results {
		if entry == nil {
			continue
		}
		entryCopy := make(map[string]any, len(entry))
		for ek, ev := range entry {
			if ek == "resolver" {
				entryCopy[ek] = ev
			} else {
				entryCopy[ek] = redactPayload(ev)
			}
		}
		out[i] = entryCopy
	}
	return out
}

func redactFailedAttempts(v any, redactPayload func(any) any) any {
	attempts, ok := v.([]map[string]any)
	if !ok {
		return redactPayload(v)
	}
	out := make([]map[string]any, len(attempts))
	for i, att := range attempts {
		if att == nil {
			continue
		}
		attCopy := make(map[string]any, len(att))
		for ak, av := range att {
			if ak == "error" {
				attCopy[ak] = redactPayload(av)
			} else {
				attCopy[ak] = av
			}
		}
		out[i] = attCopy
	}
	return out
}
