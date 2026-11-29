// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetrics_EnableDisable(t *testing.T) {
	m := &Metrics{enabled: false}

	assert.False(t, m.IsEnabled())

	m.Enable()
	assert.True(t, m.IsEnabled())

	m.Disable()
	assert.False(t, m.IsEnabled())
}

func TestMetrics_Record(t *testing.T) {
	m := &Metrics{enabled: true}

	// Record a successful execution
	m.Record(context.Background(), "test-provider", 100*time.Millisecond, true)

	metrics := m.GetMetrics("test-provider")
	require.NotNil(t, metrics)

	assert.Equal(t, uint64(1), metrics.ExecutionCount)
	assert.Equal(t, uint64(1), metrics.SuccessCount)
	assert.Equal(t, uint64(0), metrics.FailureCount)
	assert.Equal(t, uint64(100*time.Millisecond), metrics.TotalDurationNs)
	assert.NotZero(t, metrics.LastExecutionNs)
}

func TestMetrics_Record_Disabled(t *testing.T) {
	m := &Metrics{enabled: false}

	// Recording when disabled should be a no-op
	m.Record(context.Background(), "test-provider", 100*time.Millisecond, true)

	metrics := m.GetMetrics("test-provider")
	assert.Nil(t, metrics)
}

func TestMetrics_Record_Failure(t *testing.T) {
	m := &Metrics{enabled: true}

	m.Record(context.Background(), "test-provider", 50*time.Millisecond, false)

	metrics := m.GetMetrics("test-provider")
	require.NotNil(t, metrics)

	assert.Equal(t, uint64(1), metrics.ExecutionCount)
	assert.Equal(t, uint64(0), metrics.SuccessCount)
	assert.Equal(t, uint64(1), metrics.FailureCount)
}

func TestMetrics_Record_Multiple(t *testing.T) {
	m := &Metrics{enabled: true}

	m.Record(context.Background(), "test-provider", 100*time.Millisecond, true)
	m.Record(context.Background(), "test-provider", 200*time.Millisecond, true)
	m.Record(context.Background(), "test-provider", 50*time.Millisecond, false)

	metrics := m.GetMetrics("test-provider")
	require.NotNil(t, metrics)

	assert.Equal(t, uint64(3), metrics.ExecutionCount)
	assert.Equal(t, uint64(2), metrics.SuccessCount)
	assert.Equal(t, uint64(1), metrics.FailureCount)
	assert.Equal(t, uint64(350*time.Millisecond), metrics.TotalDurationNs)
}

func TestExecutionMetrics_AverageDuration(t *testing.T) {
	m := &Metrics{enabled: true}

	m.Record(context.Background(), "test-provider", 100*time.Millisecond, true)
	m.Record(context.Background(), "test-provider", 200*time.Millisecond, true)
	m.Record(context.Background(), "test-provider", 300*time.Millisecond, true)

	metrics := m.GetMetrics("test-provider")
	require.NotNil(t, metrics)

	avg := metrics.AverageDuration()
	assert.Equal(t, 200*time.Millisecond, avg)
}

func TestExecutionMetrics_AverageDuration_Empty(t *testing.T) {
	metrics := &ExecutionMetrics{}
	assert.Equal(t, time.Duration(0), metrics.AverageDuration())
}

func TestExecutionMetrics_SuccessRate(t *testing.T) {
	m := &Metrics{enabled: true}

	m.Record(context.Background(), "test-provider", 100*time.Millisecond, true)
	m.Record(context.Background(), "test-provider", 100*time.Millisecond, true)
	m.Record(context.Background(), "test-provider", 100*time.Millisecond, false)
	m.Record(context.Background(), "test-provider", 100*time.Millisecond, false)

	metrics := m.GetMetrics("test-provider")
	require.NotNil(t, metrics)

	rate := metrics.SuccessRate()
	assert.Equal(t, 50.0, rate)
}

func TestExecutionMetrics_SuccessRate_Empty(t *testing.T) {
	metrics := &ExecutionMetrics{}
	assert.Equal(t, 0.0, metrics.SuccessRate())
}

func TestMetrics_GetAllMetrics(t *testing.T) {
	m := &Metrics{enabled: true}

	m.Record(context.Background(), "provider-a", 100*time.Millisecond, true)
	m.Record(context.Background(), "provider-b", 200*time.Millisecond, false)

	all := m.GetAllMetrics()

	assert.Len(t, all, 2)
	assert.Contains(t, all, "provider-a")
	assert.Contains(t, all, "provider-b")

	assert.Equal(t, uint64(1), all["provider-a"].SuccessCount)
	assert.Equal(t, uint64(1), all["provider-b"].FailureCount)
}

func TestMetrics_Reset(t *testing.T) {
	m := &Metrics{enabled: true}

	m.Record(context.Background(), "provider-a", 100*time.Millisecond, true)
	m.Record(context.Background(), "provider-b", 200*time.Millisecond, true)

	assert.Len(t, m.GetAllMetrics(), 2)

	m.Reset()

	assert.Len(t, m.GetAllMetrics(), 0)
	assert.Nil(t, m.GetMetrics("provider-a"))
	assert.Nil(t, m.GetMetrics("provider-b"))
}

func TestMetrics_ConcurrentAccess(t *testing.T) {
	m := &Metrics{enabled: true}

	var wg sync.WaitGroup
	numGoroutines := 100
	numRecordsPerGoroutine := 100

	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < numRecordsPerGoroutine; j++ {
				m.Record(context.Background(), "concurrent-provider", time.Millisecond, true)
			}
		}()
	}

	wg.Wait()

	metrics := m.GetMetrics("concurrent-provider")
	require.NotNil(t, metrics)

	expectedCount := uint64(numGoroutines * numRecordsPerGoroutine)
	assert.Equal(t, expectedCount, metrics.ExecutionCount)
	assert.Equal(t, expectedCount, metrics.SuccessCount)
}

func TestMetrics_GetMetrics_NonExistent(t *testing.T) {
	m := &Metrics{enabled: true}
	assert.Nil(t, m.GetMetrics("non-existent-provider"))
}

func TestMetrics_RecordWithVersion_And_Formatting(t *testing.T) {
	t.Parallel()

	m := &Metrics{enabled: true}
	m.RecordWithVersion(context.Background(), "ext-plugin", "1.4.2", 40*time.Millisecond, true)
	// Subsequent unversioned Record preserves existing version.
	m.Record(context.Background(), "ext-plugin", 20*time.Millisecond, false)
	m.Record(context.Background(), "legacy", 10*time.Millisecond, true)

	ext := m.GetMetrics("ext-plugin")
	require.NotNil(t, ext)
	assert.Equal(t, "1.4.2", ext.Version)
	assert.Equal(t, uint64(2), ext.ExecutionCount)
	assert.Equal(t, uint64(1), ext.SuccessCount)
	assert.Equal(t, uint64(1), ext.FailureCount)

	all := m.GetAllMetrics()
	require.Contains(t, all, "ext-plugin")
	assert.Equal(t, "1.4.2", all["ext-plugin"].Version)
	require.Contains(t, all, "legacy")
	assert.Empty(t, all["legacy"].Version)

	header := FormatMetricsHeader()
	assert.Contains(t, header, "Provider")
	assert.Contains(t, header, "Version")
	assert.Contains(t, header, "Success %")
	assert.Equal(t, 91, MetricsTableSeparatorWidth)

	extRow := FormatMetricsRow(
		"ext-plugin",
		ext.Version,
		ext.ExecutionCount,
		ext.SuccessCount,
		ext.FailureCount,
		ext.AverageDuration().Round(time.Millisecond),
		ext.SuccessRate(),
	)
	assert.Contains(t, extRow, "ext-plugin")
	assert.Contains(t, extRow, "1.4.2")
	assert.Contains(t, extRow, "50.0%")

	leg := all["legacy"]
	legacyRow := FormatMetricsRow(
		"legacy",
		leg.Version,
		leg.ExecutionCount,
		leg.SuccessCount,
		leg.FailureCount,
		leg.AverageDuration().Round(time.Millisecond),
		leg.SuccessRate(),
	)
	assert.Contains(t, legacyRow, "legacy")
	assert.Contains(t, legacyRow, "-")
}

func TestMetrics_ConcurrentAccessWithVersion(t *testing.T) {
	t.Parallel()

	m := &Metrics{enabled: true}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if idx%2 == 0 {
					m.RecordWithVersion(context.Background(), "prov", "2.0.0", time.Millisecond, true)
				} else {
					m.Record(context.Background(), "prov", time.Millisecond, true)
				}
				_ = m.GetMetrics("prov")
				_ = m.GetAllMetrics()
			}
		}(i)
	}
	wg.Wait()

	got := m.GetMetrics("prov")
	require.NotNil(t, got)
	assert.Equal(t, "2.0.0", got.Version)
	assert.Equal(t, uint64(32*50), got.ExecutionCount)
}

func TestResolvedVersionContext_And_ExecutorMetricsVersion(t *testing.T) {
	GlobalMetrics.Reset()
	GlobalMetrics.Enable()
	t.Cleanup(func() {
		GlobalMetrics.Reset()
		GlobalMetrics.Disable()
	})

	assert.Empty(t, ResolvedVersionFromContext(context.Background()))
	ctxWithVer := WithResolvedVersion(context.Background(), "3.2.1")
	assert.Equal(t, "3.2.1", ResolvedVersionFromContext(ctxWithVer))
	assert.Empty(t, ResolvedVersionFromContext(WithResolvedVersion(context.Background(), "")))

	exec := NewExecutor()
	p := &sourceHookProvider{
		desc: &Descriptor{
			Name:         "metrics-prov",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.1.0"),
			Description:  "test",
			Capabilities: []Capability{CapabilityFrom},
		},
	}

	// Default: uses Descriptor().Version.
	_, err := exec.Execute(WithExecutionMode(context.Background(), CapabilityFrom), p, map[string]any{})
	require.NoError(t, err)
	got := GlobalMetrics.GetMetrics("metrics-prov")
	require.NotNil(t, got)
	assert.Equal(t, "1.1.0", got.Version)

	// Override via context resolved version alongside prior 1.1.0 run:
	// aggregate marks VersionMultiple while per-version buckets stay separate.
	overrideCtx := WithResolvedVersion(WithExecutionMode(context.Background(), CapabilityFrom), "2.5.0")
	_, err = exec.Execute(overrideCtx, p, map[string]any{})
	require.NoError(t, err)
	gotMixed := GlobalMetrics.GetMetrics("metrics-prov")
	require.NotNil(t, gotMixed)
	assert.Equal(t, VersionMultiple, gotMixed.Version)
	assert.Equal(t, uint64(2), gotMixed.ExecutionCount)

	v1 := GlobalMetrics.GetMetricsForVersion("metrics-prov", "1.1.0")
	require.NotNil(t, v1)
	assert.Equal(t, uint64(1), v1.ExecutionCount)
	v2 := GlobalMetrics.GetMetricsForVersion("metrics-prov", "2.5.0")
	require.NotNil(t, v2)
	assert.Equal(t, uint64(1), v2.ExecutionCount)

	rows := GlobalMetrics.GetVersionedMetrics()
	require.Len(t, rows, 2)
	assert.Equal(t, "1.1.0", rows[0].Metrics.Version)
	assert.Equal(t, "2.5.0", rows[1].Metrics.Version)

	// Single-version override after Reset reports the exact version on the aggregate.
	GlobalMetrics.Reset()
	_, err = exec.Execute(overrideCtx, p, map[string]any{})
	require.NoError(t, err)
	gotSingleOverride := GlobalMetrics.GetMetrics("metrics-prov")
	require.NotNil(t, gotSingleOverride)
	assert.Equal(t, "2.5.0", gotSingleOverride.Version)
}

func TestMetrics_MultiVersionSeparation(t *testing.T) {
	t.Parallel()

	m := &Metrics{enabled: true}
	m.RecordWithVersion(context.Background(), "ext-plugin", "2.0.0", 30*time.Millisecond, false)
	m.RecordWithVersion(context.Background(), "ext-plugin", "1.4.2", 10*time.Millisecond, true)
	m.RecordWithVersion(context.Background(), "alpha", "1.0.0", 5*time.Millisecond, true)

	agg := m.GetMetrics("ext-plugin")
	require.NotNil(t, agg)
	assert.Equal(t, VersionMultiple, agg.Version)
	assert.Equal(t, uint64(2), agg.ExecutionCount)
	assert.Equal(t, uint64(1), agg.SuccessCount)
	assert.Equal(t, uint64(1), agg.FailureCount)

	all := m.GetAllMetrics()
	require.Contains(t, all, "ext-plugin")
	assert.Equal(t, VersionMultiple, all["ext-plugin"].Version)
	assert.Equal(t, "1.0.0", all["alpha"].Version)

	v142 := m.GetMetricsForVersion("ext-plugin", "1.4.2")
	require.NotNil(t, v142)
	assert.Equal(t, "1.4.2", v142.Version)
	assert.Equal(t, uint64(1), v142.ExecutionCount)
	assert.Equal(t, uint64(1), v142.SuccessCount)

	v200 := m.GetMetricsForVersion("ext-plugin", "2.0.0")
	require.NotNil(t, v200)
	assert.Equal(t, "2.0.0", v200.Version)
	assert.Equal(t, uint64(1), v200.ExecutionCount)
	assert.Equal(t, uint64(1), v200.FailureCount)

	assert.Nil(t, m.GetMetricsForVersion("ext-plugin", "9.9.9"))
	assert.Nil(t, m.GetMetricsForVersion("unknown", "1.0.0"))

	rows := m.GetVersionedMetrics()
	require.Len(t, rows, 3)
	assert.Equal(t, "alpha", rows[0].Provider)
	assert.Equal(t, "1.0.0", rows[0].Metrics.Version)
	assert.Equal(t, "ext-plugin", rows[1].Provider)
	assert.Equal(t, "1.4.2", rows[1].Metrics.Version)
	assert.Equal(t, "ext-plugin", rows[2].Provider)
	assert.Equal(t, "2.0.0", rows[2].Metrics.Version)
}

func BenchmarkMetrics_RecordWithVersion(b *testing.B) {
	m := &Metrics{enabled: true}
	ctx := context.Background()
	m.RecordWithVersion(ctx, "static", "1.0.0", time.Millisecond, true)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		m.RecordWithVersion(ctx, "static", "1.0.0", time.Millisecond, true)
	}
}
