// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/metrics"
)

// MetricsTableSeparatorWidth is the horizontal rule width for the human-readable
// provider execution metrics table rendered on stderr.
const MetricsTableSeparatorWidth = 91

// VersionMultiple marks an aggregated provider metrics entry whose executions
// spanned more than one distinct resolved version.
const VersionMultiple = "multiple"

var versionMultipleValue = VersionMultiple

const resolvedVersionContextKey scafctlContextKey = "scafctl.provider.resolvedVersion"

// WithResolvedVersion attaches the authoritative resolved provider version to ctx
// so Executor.Execute records the catalog-resolved plugin version in GlobalMetrics.
func WithResolvedVersion(ctx context.Context, version string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if version == "" {
		return ctx
	}
	return context.WithValue(ctx, resolvedVersionContextKey, version)
}

// ResolvedVersionFromContext returns the authoritative provider version attached
// via WithResolvedVersion, or an empty string when unset.
func ResolvedVersionFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(resolvedVersionContextKey).(string)
	return v
}

// FormatMetricsHeader returns the column header row for the stderr metrics summary table.
func FormatMetricsHeader() string {
	return fmt.Sprintf("%-25s %-12s %8s %8s %8s %12s %12s",
		"Provider", "Version", "Total", "Success", "Failure", "Avg Duration", "Success %")
}

// FormatMetricsRow formats a single provider row for the stderr metrics summary table.
func FormatMetricsRow(name, version string, total, success, failure uint64, avgDuration time.Duration, successRate float64) string {
	if version == "" {
		version = "-"
	}
	return fmt.Sprintf("%-25s %-12s %8d %8d %8d %12s %11.1f%%",
		name, version, total, success, failure, avgDuration, successRate)
}

// ExecutionMetrics tracks execution statistics for a provider.
type ExecutionMetrics struct {
	Version         string `json:"version,omitempty" yaml:"version,omitempty" doc:"Resolved provider version" maxLength:"64" example:"1.0.0"`
	ExecutionCount  uint64 `json:"executionCount" yaml:"executionCount" doc:"Total number of executions"`
	SuccessCount    uint64 `json:"successCount" yaml:"successCount" doc:"Number of successful executions"`
	FailureCount    uint64 `json:"failureCount" yaml:"failureCount" doc:"Number of failed executions"`
	TotalDurationNs uint64 `json:"totalDurationNs" yaml:"totalDurationNs" doc:"Total execution duration in nanoseconds"`
	LastExecutionNs uint64 `json:"lastExecutionNs" yaml:"lastExecutionNs" doc:"Timestamp of last execution in nanoseconds since epoch"`
}

// VersionMetrics pairs a provider name with the execution statistics
// recorded for a single resolved version.
type VersionMetrics struct {
	Provider string            `json:"provider" yaml:"provider" doc:"Provider name" maxLength:"256" example:"http"`
	Metrics  *ExecutionMetrics `json:"metrics" yaml:"metrics" doc:"Execution statistics for this provider version"`
}

type providerMetricsEntry struct {
	aggregate  ExecutionMetrics
	versionPtr atomic.Pointer[string]

	verMu     sync.RWMutex
	byVersion map[string]*ExecutionMetrics
}

// AverageDuration returns the average execution duration.
func (m *ExecutionMetrics) AverageDuration() time.Duration {
	count := atomic.LoadUint64(&m.ExecutionCount)
	if count == 0 {
		return 0
	}
	totalNs := atomic.LoadUint64(&m.TotalDurationNs)
	//nolint:gosec // Integer overflow is not a concern for duration averaging
	return time.Duration(totalNs / count)
}

// SuccessRate returns the success rate as a percentage (0-100).
func (m *ExecutionMetrics) SuccessRate() float64 {
	count := atomic.LoadUint64(&m.ExecutionCount)
	if count == 0 {
		return 0
	}
	success := atomic.LoadUint64(&m.SuccessCount)
	return float64(success) / float64(count) * 100
}

// Metrics provides global provider metrics collection.
// It is safe for concurrent use.
type Metrics struct {
	enabled   bool
	mu        sync.RWMutex
	providers sync.Map // map[string]*providerMetricsEntry
}

// GlobalMetrics is the default metrics collector.
// Metrics collection is disabled by default; call Enable() to turn it on.
var GlobalMetrics = &Metrics{enabled: false}

// Enable turns on metrics collection.
func (m *Metrics) Enable() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = true
}

// Disable turns off metrics collection.
func (m *Metrics) Disable() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = false
}

// IsEnabled returns whether metrics collection is enabled.
func (m *Metrics) IsEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled
}

// Record records an execution result for a provider without a version string.
// When metrics collection is enabled, results are written to both the in-memory
// store and the global OTel MeterProvider.
func (m *Metrics) Record(ctx context.Context, providerName string, duration time.Duration, success bool) {
	m.RecordWithVersion(ctx, providerName, "", duration, success)
}

func (e *providerMetricsEntry) updateAggregateVersion(version string) {
	if version == "" {
		return
	}
	for {
		cur := e.versionPtr.Load()
		if cur == nil {
			v := version
			if e.versionPtr.CompareAndSwap(nil, &v) {
				return
			}
			continue
		}
		if *cur == version || *cur == VersionMultiple {
			return
		}
		if e.versionPtr.CompareAndSwap(cur, &versionMultipleValue) {
			return
		}
	}
}

func addExecutionSample(target *ExecutionMetrics, durationNs, nowNs uint64, success bool) {
	atomic.AddUint64(&target.ExecutionCount, 1)
	atomic.AddUint64(&target.TotalDurationNs, durationNs)
	atomic.StoreUint64(&target.LastExecutionNs, nowNs)
	if success {
		atomic.AddUint64(&target.SuccessCount, 1)
	} else {
		atomic.AddUint64(&target.FailureCount, 1)
	}
}

// RecordWithVersion records an execution result and resolved provider version.
// Per-(provider, version) counters are tracked independently while the
// provider-keyed aggregate marks mixed non-empty versions with VersionMultiple.
// When metrics collection is enabled, results are written to both the in-memory
// store and the global OTel MeterProvider.
func (m *Metrics) RecordWithVersion(ctx context.Context, providerName, version string, duration time.Duration, success bool) {
	if !m.IsEnabled() {
		return
	}

	// Record to OTel.
	metrics.RecordProviderExecution(ctx, providerName, duration.Seconds(), success)

	var entry *providerMetricsEntry
	if pm, ok := m.providers.Load(providerName); ok {
		entry, _ = pm.(*providerMetricsEntry)
	}
	if entry == nil {
		initEntry := &providerMetricsEntry{
			byVersion: map[string]*ExecutionMetrics{
				version: {Version: version},
			},
		}
		if version != "" {
			v := version
			initEntry.versionPtr.Store(&v)
		}
		pm, loaded := m.providers.LoadOrStore(providerName, initEntry)
		var ok bool
		entry, ok = pm.(*providerMetricsEntry)
		if !ok {
			return
		}
		if loaded {
			entry.updateAggregateVersion(version)
		}
	} else {
		entry.updateAggregateVersion(version)
	}

	//nolint:gosec // Duration nanoseconds and Unix timestamps do not overflow uint64 for realistic bounds
	durationNs := uint64(duration.Nanoseconds())
	//nolint:gosec // Unix timestamp will not overflow uint64
	nowNs := uint64(time.Now().UnixNano())

	addExecutionSample(&entry.aggregate, durationNs, nowNs, success)

	entry.verMu.RLock()
	vm := entry.byVersion[version]
	entry.verMu.RUnlock()
	if vm == nil {
		entry.verMu.Lock()
		if entry.byVersion == nil {
			entry.byVersion = make(map[string]*ExecutionMetrics, 1)
		}
		vm = entry.byVersion[version]
		if vm == nil {
			vm = &ExecutionMetrics{Version: version}
			entry.byVersion[version] = vm
		}
		entry.verMu.Unlock()
	}
	addExecutionSample(vm, durationNs, nowNs, success)
}

func snapshotCounters(src *ExecutionMetrics, version string) *ExecutionMetrics {
	return &ExecutionMetrics{
		Version:         version,
		ExecutionCount:  atomic.LoadUint64(&src.ExecutionCount),
		SuccessCount:    atomic.LoadUint64(&src.SuccessCount),
		FailureCount:    atomic.LoadUint64(&src.FailureCount),
		TotalDurationNs: atomic.LoadUint64(&src.TotalDurationNs),
		LastExecutionNs: atomic.LoadUint64(&src.LastExecutionNs),
	}
}

func snapshotProviderAggregate(entry *providerMetricsEntry) *ExecutionMetrics {
	ver := entry.aggregate.Version
	if vp := entry.versionPtr.Load(); vp != nil {
		ver = *vp
	}
	return snapshotCounters(&entry.aggregate, ver)
}

// GetMetrics returns an aggregated snapshot of metrics for a specific provider.
// When multiple distinct non-empty versions were recorded for providerName,
// Version is set to VersionMultiple ("multiple").
// Returns nil if no metrics have been recorded for the provider.
func (m *Metrics) GetMetrics(providerName string) *ExecutionMetrics {
	if pm, ok := m.providers.Load(providerName); ok {
		if entry, ok := pm.(*providerMetricsEntry); ok {
			return snapshotProviderAggregate(entry)
		}
	}
	return nil
}

// GetMetricsForVersion returns a snapshot of metrics recorded for a specific
// (providerName, version) pair, or nil if no executions matched that pair.
func (m *Metrics) GetMetricsForVersion(providerName, version string) *ExecutionMetrics {
	pm, ok := m.providers.Load(providerName)
	if !ok {
		return nil
	}
	entry, ok := pm.(*providerMetricsEntry)
	if !ok {
		return nil
	}
	entry.verMu.RLock()
	vm := entry.byVersion[version]
	entry.verMu.RUnlock()
	if vm == nil {
		return nil
	}
	return snapshotCounters(vm, vm.Version)
}

// GetAllMetrics returns a map of aggregated provider metrics keyed by provider name.
// When multiple distinct non-empty versions were recorded under one provider name,
// that entry's Version is VersionMultiple ("multiple").
// The returned map is a copy and safe to modify.
func (m *Metrics) GetAllMetrics() map[string]*ExecutionMetrics {
	result := make(map[string]*ExecutionMetrics)
	m.providers.Range(func(key, value any) bool {
		name, ok := key.(string)
		if !ok {
			return true
		}
		entry, ok := value.(*providerMetricsEntry)
		if !ok {
			return true
		}
		result[name] = snapshotProviderAggregate(entry)
		return true
	})
	return result
}

// GetVersionedMetrics returns per-(provider, version) execution metrics sorted
// deterministically by provider name and version.
func (m *Metrics) GetVersionedMetrics() []*VersionMetrics {
	var rows []*VersionMetrics
	m.providers.Range(func(key, value any) bool {
		name, ok := key.(string)
		if !ok {
			return true
		}
		entry, ok := value.(*providerMetricsEntry)
		if !ok {
			return true
		}
		entry.verMu.RLock()
		for ver, vm := range entry.byVersion {
			rows = append(rows, &VersionMetrics{
				Provider: name,
				Metrics:  snapshotCounters(vm, ver),
			})
		}
		entry.verMu.RUnlock()
		return true
	})
	slices.SortFunc(rows, func(a, b *VersionMetrics) int {
		if c := cmp.Compare(a.Provider, b.Provider); c != 0 {
			return c
		}
		return cmp.Compare(a.Metrics.Version, b.Metrics.Version)
	})
	return rows
}

// Reset clears all collected metrics.
func (m *Metrics) Reset() {
	m.providers.Range(func(key, _ any) bool {
		m.providers.Delete(key)
		return true
	})
}
