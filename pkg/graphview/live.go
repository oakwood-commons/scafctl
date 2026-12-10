// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
)

const (
	// DefaultLiveTickInterval is the elapsed-time refresh cadence while at
	// least one node is actively running.
	DefaultLiveTickInterval = 250 * time.Millisecond

	// DefaultStreamPublishInterval throttles snapshot publications triggered by
	// rapid per-action stdout/stderr stream writes.
	DefaultStreamPublishInterval = 100 * time.Millisecond
)

// LiveOptions configures LiveActionAdapter and LiveResolverAdapter.
type LiveOptions struct {
	// Title is the base heading shown in the live graph view.
	Title string

	// Where is an optional per-item CEL filter applied to live graph views.
	Where string

	// RedactString scrubs sensitive or credential substrings from live errors
	// and captured stdout/stderr previews.
	RedactString func(string) string

	// RedactValue scrubs sensitive resolver values, tracked credentials, and
	// sensitive output values from structured workflow outputs before attaching
	// them to the final graph view.
	RedactValue func(any) any

	// TickInterval sets the periodic elapsed-duration refresh cadence.
	// Zero uses DefaultLiveTickInterval; negative values disable the ticker.
	TickInterval time.Duration

	// StreamPublishInterval throttles snapshot publishes triggered by stream
	// writes. Zero uses DefaultStreamPublishInterval; negative disables throttling.
	StreamPublishInterval time.Duration

	// OutputBufferLines sets the per-action LineRingBuffer line capacity.
	// Values <= 0 use DefaultOutputBufferLines.
	OutputBufferLines int
}

func normalizeLiveOptions(opts LiveOptions, defaultTitle string) LiveOptions {
	if strings.TrimSpace(opts.Title) == "" {
		opts.Title = defaultTitle
	}
	if opts.TickInterval == 0 {
		opts.TickInterval = DefaultLiveTickInterval
	}
	if opts.StreamPublishInterval == 0 {
		opts.StreamPublishInterval = DefaultStreamPublishInterval
	}
	if opts.OutputBufferLines <= 0 {
		opts.OutputBufferLines = DefaultOutputBufferLines
	}
	return opts
}

// NewFailureGraphView builds a single-node failed View for surfacing pre-graph
// or post-execution errors inside the live graph TUI.
func NewFailureGraphView(title, message string) *View {
	t := strings.TrimSpace(title)
	if t == "" {
		t = "Execution Failed"
	}
	msg := strings.TrimSpace(message)
	return &View{
		Title: fmt.Sprintf("%s (failed)", t),
		Nodes: []Node{
			{
				ID:       "__error",
				Label:    "Error",
				Kind:     "summary",
				Phase:    1,
				Status:   "failed",
				Subtitle: firstLine(msg),
				Error:    msg,
			},
		},
		Summary: map[string]any{
			"status": "failed",
			"error":  msg,
		},
	}
}

type liveTicker struct {
	mu      sync.Mutex
	stopCh  chan struct{}
	wg      sync.WaitGroup
	running bool
}

func (t *liveTicker) start(interval time.Duration, onTick func(time.Time)) {
	if interval <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running {
		return
	}
	stopCh := make(chan struct{})
	t.stopCh = stopCh
	t.running = true
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case now := <-ticker.C:
				onTick(now)
			}
		}
	}()
}

func (t *liveTicker) stop() {
	t.mu.Lock()
	if !t.running {
		t.mu.Unlock()
		return
	}
	stopCh := t.stopCh
	t.running = false
	t.stopCh = nil
	t.mu.Unlock()

	close(stopCh)
	t.wg.Wait()
}

type liveNodeState struct {
	id               string
	label            string
	kind             string
	phase            int
	dependsOn        []string
	status           string
	provider         string
	section          string
	nodeType         string
	conditional      bool
	onCriticalPath   bool
	crossSectionRefs []string
	forEachFrom      string
	startedAt        time.Time
	duration         time.Duration
	hasDuration      bool
	errText          string
	skipReason       string
	cancelled        bool
	retryAttempt     int
	retryMax         int
	forEachCompleted int
	forEachTotal     int
}

func (s *liveNodeState) effectiveDuration(now time.Time) time.Duration {
	if s.hasDuration {
		return s.duration
	}
	if s.status == "running" && !s.startedAt.IsZero() {
		if d := now.Sub(s.startedAt); d > 0 {
			return d
		}
	}
	return 0
}

func (s *liveNodeState) buildSubtitle(now time.Time, lastLine string) string {
	var parts []string
	if s.section == "finally" {
		parts = append(parts, "finally")
	}
	switch {
	case s.cancelled:
		parts = append(parts, "cancelled")
		if d := s.effectiveDuration(now); d > 0 {
			parts = append(parts, format.Duration(d))
		}
	case s.status == "skipped":
		if s.skipReason != "" {
			parts = append(parts, fmt.Sprintf("skipped (%s)", s.skipReason))
		} else {
			parts = append(parts, "skipped")
		}
	case s.status == "pending":
		parts = append(parts, "pending")
	case s.status == "running":
		if s.forEachTotal > 0 {
			parts = append(parts, fmt.Sprintf("%d/%d", s.forEachCompleted, s.forEachTotal))
		}
		if s.retryMax > 0 && s.retryAttempt > 0 {
			parts = append(parts, fmt.Sprintf("retry %d/%d", s.retryAttempt, s.retryMax))
		}
		if d := s.effectiveDuration(now); d > 0 {
			parts = append(parts, format.Duration(d))
		} else {
			parts = append(parts, "running")
		}
		if lastLine != "" {
			parts = append(parts, truncateInline(lastLine, DefaultInlineSummaryMaxChars))
		}
	default:
		if d := s.effectiveDuration(now); d > 0 {
			parts = append(parts, format.Duration(d))
		} else if s.provider != "" {
			parts = append(parts, s.provider)
		}
		if s.status == "failed" && s.errText != "" {
			parts = append(parts, truncateInline(firstLine(s.errText), DefaultInlineSummaryMaxChars))
		} else if lastLine != "" {
			parts = append(parts, truncateInline(lastLine, DefaultInlineSummaryMaxChars))
		}
	}
	return strings.Join(parts, " · ")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func truncateInline(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if maxChars <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	if maxChars <= 3 {
		return string(runes[:maxChars])
	}
	return string(runes[:maxChars-3]) + "..."
}

func countStatuses(nodes map[string]*liveNodeState) (total, succeeded, running, failed, skipped, pending int) {
	total = len(nodes)
	for _, n := range nodes {
		switch n.status {
		case "succeeded":
			succeeded++
		case "running":
			running++
		case "failed":
			failed++
		case "skipped":
			skipped++
		default:
			pending++
		}
	}
	return total, succeeded, running, failed, skipped, pending
}

func overallLiveStatus(total, succeeded, running, failed, skipped, pending int) string {
	if running > 0 {
		return "running"
	}
	if failed > 0 && pending == 0 {
		return "failed"
	}
	if total > 0 && pending == 0 && (succeeded+skipped) == total {
		return "succeeded"
	}
	return "running"
}

func buildSnapshotsFromNodes(
	opts LiveOptions,
	startedAt time.Time,
	nodes map[string]*liveNodeState,
	buffers map[string]*LineRingBuffer,
	now time.Time,
) *View {
	total, succeeded, running, failed, skipped, pending := countStatuses(nodes)
	overall := overallLiveStatus(total, succeeded, running, failed, skipped, pending)
	elapsed := format.Duration(max(now.Sub(startedAt), 0))
	title := fmt.Sprintf("%s (%s · %s)", opts.Title, overall, elapsed)

	summary := map[string]any{
		"status":    overall,
		"elapsed":   elapsed,
		"total":     total,
		"succeeded": succeeded,
		"running":   running,
		"failed":    failed,
		"skipped":   skipped,
		"pending":   pending,
	}

	graphNodes := make([]Node, 0, len(nodes))
	for _, st := range nodes {
		var outPreview, lastLine string
		if buf := buffers[st.id]; buf != nil {
			outPreview = buf.String()
			lastLine = buf.LastNonEmptyLine()
		}
		durStr := ""
		if d := st.effectiveDuration(now); d > 0 {
			durStr = format.Duration(d)
		}
		graphNodes = append(graphNodes, Node{
			ID:               st.id,
			Label:            st.label,
			Kind:             st.kind,
			Phase:            max(st.phase, 1),
			DependsOn:        slices.Clone(st.dependsOn),
			Status:           st.status,
			Duration:         durStr,
			Subtitle:         st.buildSubtitle(now, lastLine),
			Provider:         st.provider,
			Section:          st.section,
			Type:             st.nodeType,
			Conditional:      st.conditional,
			OnCriticalPath:   st.onCriticalPath,
			Error:            st.errText,
			CrossSectionRefs: slices.Clone(st.crossSectionRefs),
			ForEachFrom:      st.forEachFrom,
			Output:           outPreview,
		})
	}
	sortNodes(graphNodes)
	view := &View{
		Title:   title,
		Nodes:   graphNodes,
		Summary: summary,
	}
	if opts.Where != "" {
		if filtered, err := FilterWhere(view, opts.Where); err == nil {
			return filtered
		}
	}
	return view
}

func uniqueNodeID(nodes []Node, base string) string {
	existing := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		existing[n.ID] = struct{}{}
	}
	if _, taken := existing[base]; !taken {
		return base
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s_%d", base, i)
		if _, taken := existing[candidate]; !taken {
			return candidate
		}
	}
}

func sortedOutputItems(outputs map[string]any) []OutputItem {
	if len(outputs) == 0 {
		return nil
	}
	items := make([]OutputItem, 0, len(outputs))
	for name, val := range outputs {
		items = append(items, OutputItem{
			Name:  name,
			Value: val,
		})
	}
	slices.SortFunc(items, func(a, b OutputItem) int {
		return strings.Compare(a.Name, b.Name)
	})
	return items
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// LiveActionAdapter bridges action.ProgressCallback (and optionally a preceding
// resolver phase) plus per-action bounded output capture onto a non-blocking
// latest-wins kvx.WithUpdates channel.
type LiveActionAdapter struct {
	opts LiveOptions
	pub  *tui.LivePublisher

	mu                sync.Mutex
	startedAt         time.Time
	currentPhase      int
	inFinally         bool
	mainPhases        int
	actionGraph       *action.Graph
	nodes             map[string]*liveNodeState
	buffers           map[string]*LineRingBuffer
	lastStreamPublish time.Time

	ticker liveTicker
}

// NewLiveActionAdapter creates a LiveActionAdapter initialized from graph (may
// be nil when starting in a preceding resolver phase before LoadActionGraph is
// called).
func NewLiveActionAdapter(graph *action.Graph, opts LiveOptions) *LiveActionAdapter {
	opts = normalizeLiveOptions(opts, "Action Execution Graph")

	a := &LiveActionAdapter{
		opts:      opts,
		pub:       tui.NewLivePublisher(),
		startedAt: time.Now(),
		nodes:     make(map[string]*liveNodeState),
		buffers:   make(map[string]*LineRingBuffer),
	}
	if graph != nil {
		a.loadActionGraphLocked(graph)
	}
	return a
}

func (a *LiveActionAdapter) scrub(s string) string {
	if s == "" || a.opts.RedactString == nil {
		return s
	}
	return a.opts.RedactString(s)
}

func (a *LiveActionAdapter) loadActionGraphLocked(graph *action.Graph) {
	a.actionGraph = graph
	a.nodes = make(map[string]*liveNodeState)
	a.currentPhase = 0
	a.inFinally = false
	if graph == nil {
		a.mainPhases = 0
		return
	}
	a.mainPhases = len(graph.ExecutionOrder)
	base := FromActionGraph(graph)
	for _, n := range base.Nodes {
		status := n.Status
		if status == "" {
			status = "pending"
		}
		a.nodes[n.ID] = &liveNodeState{
			id:               n.ID,
			label:            n.Label,
			kind:             n.Kind,
			phase:            max(n.Phase, 1),
			dependsOn:        slices.Clone(n.DependsOn),
			status:           status,
			provider:         n.Provider,
			section:          n.Section,
			conditional:      n.Conditional,
			crossSectionRefs: slices.Clone(n.CrossSectionRefs),
			forEachFrom:      n.ForEachFrom,
		}
	}
}

// SetResolverGraph seeds initial resolver-phase nodes before actions begin
// (used by run solution and run action when resolvers execute first).
func (a *LiveActionAdapter) SetResolverGraph(graph *resolver.Graph) {
	if graph == nil {
		return
	}
	base := FromResolverGraph(graph)
	a.mu.Lock()
	a.nodes = make(map[string]*liveNodeState, len(base.Nodes))
	for _, n := range base.Nodes {
		a.nodes[n.ID] = &liveNodeState{
			id:             n.ID,
			label:          n.Label,
			kind:           "resolver",
			phase:          max(n.Phase, 1),
			dependsOn:      slices.Clone(n.DependsOn),
			status:         "pending",
			nodeType:       n.Type,
			conditional:    n.Conditional,
			onCriticalPath: n.OnCriticalPath,
		}
	}
	a.mu.Unlock()
}

// LoadActionGraph switches the live view from a preceding resolver phase to the
// built action execution graph and publishes an immediate snapshot.
func (a *LiveActionAdapter) LoadActionGraph(graph *action.Graph) {
	a.mu.Lock()
	a.loadActionGraphLocked(graph)
	seq, snap := a.nextSnapshotLocked(time.Now())
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// ResolverCallback returns a resolver.ProgressCallback that streams resolver
// phase progress through this adapter before actions execute.
func (a *LiveActionAdapter) ResolverCallback() resolver.ProgressCallback {
	return &liveActionResolverBridge{parent: a}
}

type liveActionResolverBridge struct {
	parent *LiveActionAdapter
}

func (b *liveActionResolverBridge) OnPhaseStart(phaseNum int, resolverNames []string) {
	now := time.Now()
	b.parent.mu.Lock()
	b.parent.currentPhase = phaseNum
	for _, name := range resolverNames {
		st := b.parent.ensureResolverNodeLocked(name, phaseNum)
		st.status = "running"
		st.startedAt = now
	}
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (b *liveActionResolverBridge) OnResolverComplete(resolverName string, elapsed time.Duration) {
	now := time.Now()
	b.parent.mu.Lock()
	st := b.parent.ensureResolverNodeLocked(resolverName, max(b.parent.currentPhase, 1))
	st.status = "succeeded"
	st.duration = elapsed
	st.hasDuration = true
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (b *liveActionResolverBridge) OnResolverFailed(resolverName string, _ error) {
	now := time.Now()
	b.parent.mu.Lock()
	st := b.parent.ensureResolverNodeLocked(resolverName, max(b.parent.currentPhase, 1))
	st.status = "failed"
	if !st.startedAt.IsZero() {
		st.duration = now.Sub(st.startedAt)
		st.hasDuration = true
	}
	// Omit raw error text while resolvers are still in flight so sensitive
	// resolver values cannot surface before post-execution redaction runs.
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (b *liveActionResolverBridge) OnResolverSkipped(resolverName string) {
	now := time.Now()
	b.parent.mu.Lock()
	st := b.parent.ensureResolverNodeLocked(resolverName, max(b.parent.currentPhase, 1))
	st.status = "skipped"
	st.skipReason = "condition"
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (a *LiveActionAdapter) ensureResolverNodeLocked(name string, phase int) *liveNodeState {
	if st, ok := a.nodes[name]; ok {
		return st
	}
	st := &liveNodeState{
		id:     name,
		label:  name,
		kind:   "resolver",
		phase:  max(phase, 1),
		status: "pending",
	}
	a.nodes[name] = st
	return st
}

func (a *LiveActionAdapter) ensureActionNodeLocked(name string) *liveNodeState {
	if st, ok := a.nodes[name]; ok {
		return st
	}
	phase := max(a.currentPhase, 1)
	section := "actions"
	kind := "action"
	if a.inFinally {
		section = "finally"
		kind = "finally"
		if phase <= a.mainPhases {
			phase = a.mainPhases + 1
		}
	}
	st := &liveNodeState{
		id:      name,
		label:   name,
		kind:    kind,
		phase:   phase,
		status:  "pending",
		section: section,
	}
	a.nodes[name] = st
	return st
}

// Updates returns the read-only update channel to pass to kvx.WithOutputUpdates.
func (a *LiveActionAdapter) Updates() <-chan any {
	return a.pub.Channel()
}

// InitialSnapshot returns the initial snapshot to pass to kvx before execution begins.
func (a *LiveActionAdapter) InitialSnapshot() any {
	return a.Snapshot()
}

// Snapshot returns a thread-safe deep copy of the current live execution view.
func (a *LiveActionAdapter) Snapshot() any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.buildSnapshotLocked(time.Now())
}

func (a *LiveActionAdapter) buildSnapshotLocked(now time.Time) any {
	return buildSnapshotsFromNodes(a.opts, a.startedAt, a.nodes, a.buffers, now)
}

func (a *LiveActionAdapter) nextSnapshotLocked(now time.Time) (uint64, any) {
	return a.pub.NextSeq(), a.buildSnapshotLocked(now)
}

// StreamFactory returns a per-action IOStreams factory suitable for
// action.WithPerActionStreams. Each action receives a bounded LineRingBuffer
// capturing stdout and stderr without touching the alt-screen terminal.
func (a *LiveActionAdapter) StreamFactory() func(actionName string) *provider.IOStreams {
	return func(actionName string) *provider.IOStreams {
		buf := a.getOrCreateBuffer(actionName)
		return &provider.IOStreams{
			Out:    buf,
			ErrOut: buf,
		}
	}
}

func (a *LiveActionAdapter) getOrCreateBuffer(actionName string) *LineRingBuffer {
	a.mu.Lock()
	defer a.mu.Unlock()
	if buf, ok := a.buffers[actionName]; ok {
		return buf
	}
	buf := NewLineRingBuffer(
		a.opts.OutputBufferLines,
		WithRingBufferRedact(a.opts.RedactString),
		WithRingBufferOnWrite(a.onStreamWrite),
	)
	a.buffers[actionName] = buf
	return buf
}

func (a *LiveActionAdapter) onStreamWrite() {
	now := time.Now()
	a.mu.Lock()
	if a.opts.StreamPublishInterval > 0 && !a.lastStreamPublish.IsZero() && now.Sub(a.lastStreamPublish) < a.opts.StreamPublishInterval {
		a.mu.Unlock()
		return
	}
	a.lastStreamPublish = now
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// CapturedOutput returns the captured stdout/stderr preview for actionName.
func (a *LiveActionAdapter) CapturedOutput(actionName string) string {
	a.mu.Lock()
	buf := a.buffers[actionName]
	a.mu.Unlock()
	if buf == nil {
		return ""
	}
	return buf.String()
}

// Start launches the background elapsed-time refresh ticker. Idempotent.
func (a *LiveActionAdapter) Start() {
	a.ticker.start(a.opts.TickInterval, func(now time.Time) {
		a.mu.Lock()
		hasRunning := false
		for _, st := range a.nodes {
			if st.status == "running" {
				hasRunning = true
				break
			}
		}
		var seq uint64
		var snap any
		if hasRunning {
			seq, snap = a.nextSnapshotLocked(now)
		}
		a.mu.Unlock()
		if snap != nil {
			a.pub.PublishSeq(seq, snap)
		}
	})
}

// Stop halts the background ticker goroutine and waits for it to exit. Idempotent.
func (a *LiveActionAdapter) Stop() {
	a.ticker.stop()
}

// Finish stops the ticker, delivers finalPayload (replacing any pending
// intermediate snapshot), and closes the updates channel cleanly.
func (a *LiveActionAdapter) Finish(finalPayload any) {
	a.Stop()
	a.mu.Lock()
	if finalPayload != nil {
		a.pub.Publish(finalPayload)
	}
	a.pub.Close()
	a.mu.Unlock()
}

// Close stops the ticker and closes the updates channel without publishing a
// final payload (used on early TUI exit / cancellation).
func (a *LiveActionAdapter) Close() {
	a.Stop()
	a.pub.Close()
}

// FinalGraphView builds the completed x-kvx-graph View enriched with captured
// per-action output previews and redacted workflow outputs in Summary.
func (a *LiveActionAdapter) FinalGraphView(result *action.ExecutionResult) (*View, error) {
	a.mu.Lock()
	graph := a.actionGraph
	if result != nil && result.Graph != nil {
		graph = result.Graph
	}
	buffers := maps.Clone(a.buffers)
	a.mu.Unlock()

	view := FromActionExecution(graph, result, a.opts.RedactString)
	if a.opts.Title != "" {
		status := ""
		if result != nil {
			status = NormalizeStatus(string(result.FinalStatus))
		}
		if status != "" && result != nil {
			view.Title = fmt.Sprintf("%s (%s · %s)", a.opts.Title, status, format.Duration(result.Duration()))
		} else {
			view.Title = a.opts.Title
		}
	}

	var sensOutputVals []any
	if result != nil && len(result.Outputs) > 0 {
		for _, out := range result.Outputs {
			if out.Sensitive && out.Value != nil {
				sensOutputVals = append(sensOutputVals, out.Value)
			}
		}
	}
	scrubSensitiveOutputs := func(s string) string {
		if s == "" || len(sensOutputVals) == 0 {
			return s
		}
		if redacted, ok := redact.DisplayAny(s, sensOutputVals, nil).(string); ok {
			return redacted
		}
		return s
	}

	for i := range view.Nodes {
		n := &view.Nodes[i]
		var captured string
		if buf := buffers[n.ID]; buf != nil {
			captured = buf.String()
		}
		if captured == "" && result != nil {
			if ar := result.Actions[n.ID]; ar != nil {
				captured = a.scrub(extractResultStreams(ar.Results))
			}
		}
		if captured != "" {
			n.Output = scrubSensitiveOutputs(captured)
		}
		if n.Error != "" {
			n.Error = scrubSensitiveOutputs(n.Error)
		}
	}

	if view.Summary == nil {
		view.Summary = make(map[string]any)
	}
	if result != nil {
		overallStatus := NormalizeStatus(string(result.FinalStatus))
		dur := format.Duration(result.Duration())
		view.Summary["status"] = overallStatus
		view.Summary["duration"] = dur

		var outputs map[string]any
		if len(result.Outputs) > 0 {
			outputs = make(map[string]any, len(result.Outputs))
			for name, out := range result.Outputs {
				if out.Sensitive && out.Value != nil {
					outputs[name] = redact.RedactedPlaceholder
					continue
				}
				val := out.Value
				if val != nil && a.opts.RedactValue != nil {
					val = a.opts.RedactValue(val)
				}
				if val != nil && len(sensOutputVals) > 0 {
					val = redact.DisplayAny(val, sensOutputVals, nil)
				}
				outputs[name] = val
			}
			view.Summary["outputs"] = outputs
		}

		maxPhase := 0
		totalNodes := len(view.Nodes)
		succeededCount := 0
		failedCount := 0
		for _, n := range view.Nodes {
			if n.Phase > maxPhase {
				maxPhase = n.Phase
			}
			switch n.Status {
			case "succeeded":
				succeededCount++
			case "failed":
				failedCount++
			}
		}

		var terminalNode Node
		if len(outputs) > 0 {
			countLabel := fmt.Sprintf("%d outputs", len(outputs))
			if len(outputs) == 1 {
				countLabel = "1 output"
			}
			subParts := []string{dur, countLabel}
			if failedCount > 0 {
				subParts = append(subParts, fmt.Sprintf("%d failed", failedCount))
			}
			terminalNode = Node{
				ID:       uniqueNodeID(view.Nodes, "__outputs"),
				Label:    "Outputs",
				Kind:     "outputs",
				Phase:    maxPhase + 1,
				Status:   overallStatus,
				Duration: dur,
				Subtitle: joinNonEmpty(" · ", subParts...),
				Outputs:  sortedOutputItems(outputs),
			}
		} else {
			label := "Run Complete"
			switch overallStatus {
			case "failed":
				label = "Run Failed"
			case "warning":
				label = "Partial Success"
			}
			var countPart string
			if failedCount > 0 {
				countPart = fmt.Sprintf("%d failed", failedCount)
			} else if totalNodes > 0 {
				countPart = fmt.Sprintf("%d/%d succeeded", succeededCount, totalNodes)
			}
			terminalNode = Node{
				ID:       uniqueNodeID(view.Nodes, "__summary"),
				Label:    label,
				Kind:     "summary",
				Phase:    maxPhase + 1,
				Status:   overallStatus,
				Duration: dur,
				Subtitle: joinNonEmpty(" · ", dur, countPart),
			}
		}
		view.Nodes = append(view.Nodes, terminalNode)
	}

	if a.opts.Where != "" {
		return FilterWhere(view, a.opts.Where)
	}
	return view, nil
}

func extractResultStreams(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	stdout, _ := m["stdout"].(string)
	stderr, _ := m["stderr"].(string)
	switch {
	case stdout != "" && stderr != "":
		return strings.TrimRight(stdout, "\n") + "\n" + strings.TrimRight(stderr, "\n")
	case stdout != "":
		return strings.TrimRight(stdout, "\n")
	case stderr != "":
		return strings.TrimRight(stderr, "\n")
	default:
		return ""
	}
}

// OnPhaseStart records the start of an action phase and ensures all phase
// actions exist in the live state. action.Executor passes a 0-based phase
// index, which is converted to a 1-based display phase here.
func (a *LiveActionAdapter) OnPhaseStart(phase int, actionNames []string) {
	now := time.Now()
	a.mu.Lock()
	oneBased := max(phase+1, 1)
	effPhase := oneBased
	if a.inFinally {
		effPhase = a.mainPhases + oneBased
	}
	a.currentPhase = effPhase
	for _, name := range actionNames {
		st := a.ensureActionNodeLocked(name)
		st.phase = effPhase
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnPhaseComplete publishes a snapshot at the end of a phase.
func (a *LiveActionAdapter) OnPhaseComplete(_ int) {
	now := time.Now()
	a.mu.Lock()
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnFinallyStart marks transition into the finally section.
func (a *LiveActionAdapter) OnFinallyStart() {
	now := time.Now()
	a.mu.Lock()
	a.inFinally = true
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnFinallyComplete marks completion of the finally section.
func (a *LiveActionAdapter) OnFinallyComplete() {
	now := time.Now()
	a.mu.Lock()
	a.inFinally = false
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnActionStart marks actionName as running and publishes a live snapshot.
func (a *LiveActionAdapter) OnActionStart(actionName, _ string) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "running"
	st.startedAt = now
	st.hasDuration = false
	st.errText = ""
	st.skipReason = ""
	st.cancelled = false
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnActionComplete marks actionName as succeeded and publishes a live snapshot.
func (a *LiveActionAdapter) OnActionComplete(actionName string, _ any) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "succeeded"
	if !st.startedAt.IsZero() {
		st.duration = now.Sub(st.startedAt)
		st.hasDuration = true
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnActionFailed marks actionName as failed with a scrubbed error message.
func (a *LiveActionAdapter) OnActionFailed(actionName string, err error) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "failed"
	if !st.startedAt.IsZero() {
		st.duration = now.Sub(st.startedAt)
		st.hasDuration = true
	}
	if err != nil {
		st.errText = a.scrub(err.Error())
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnActionSkipped marks actionName as skipped with reason.
func (a *LiveActionAdapter) OnActionSkipped(actionName, reason string) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "skipped"
	st.skipReason = strings.TrimSpace(reason)
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnActionTimeout marks actionName as failed due to timeout.
func (a *LiveActionAdapter) OnActionTimeout(actionName string, timeout time.Duration) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "failed"
	if timeout > 0 {
		st.duration = timeout
		st.hasDuration = true
		st.errText = fmt.Sprintf("timed out after %s", format.Duration(timeout))
	} else {
		if !st.startedAt.IsZero() {
			st.duration = now.Sub(st.startedAt)
			st.hasDuration = true
		}
		st.errText = "timed out"
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnActionCancelled marks actionName as cancelled.
func (a *LiveActionAdapter) OnActionCancelled(actionName string) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "skipped"
	st.cancelled = true
	if !st.startedAt.IsZero() {
		st.duration = now.Sub(st.startedAt)
		st.hasDuration = true
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnRetryAttempt records the current retry attempt for actionName.
func (a *LiveActionAdapter) OnRetryAttempt(actionName string, attempt, maxAttempts int, _ error) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.status = "running"
	st.retryAttempt = attempt
	st.retryMax = maxAttempts
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnForEachProgress updates iteration progress for a forEach action.
func (a *LiveActionAdapter) OnForEachProgress(actionName string, completed, total int) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureActionNodeLocked(actionName)
	st.forEachCompleted = completed
	st.forEachTotal = total
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// Compile-time check that LiveActionAdapter implements action.ProgressCallback.
var _ action.ProgressCallback = (*LiveActionAdapter)(nil)

// LiveResolverAdapter bridges resolver.ProgressCallback onto a non-blocking
// latest-wins kvx.WithUpdates channel for run resolver -o graph -i.
type LiveResolverAdapter struct {
	opts  LiveOptions
	pub   *tui.LivePublisher
	graph *resolver.Graph

	mu           sync.Mutex
	startedAt    time.Time
	currentPhase int
	nodes        map[string]*liveNodeState

	ticker liveTicker
}

// NewLiveResolverAdapter creates a LiveResolverAdapter seeded from graph.
func NewLiveResolverAdapter(graph *resolver.Graph, opts LiveOptions) *LiveResolverAdapter {
	opts = normalizeLiveOptions(opts, "Resolver Execution Graph")

	a := &LiveResolverAdapter{
		opts:      opts,
		pub:       tui.NewLivePublisher(),
		graph:     graph,
		startedAt: time.Now(),
		nodes:     make(map[string]*liveNodeState),
	}
	if graph != nil {
		base := FromResolverGraph(graph)
		for _, n := range base.Nodes {
			a.nodes[n.ID] = &liveNodeState{
				id:             n.ID,
				label:          n.Label,
				kind:           "resolver",
				phase:          max(n.Phase, 1),
				dependsOn:      slices.Clone(n.DependsOn),
				status:         "pending",
				nodeType:       n.Type,
				conditional:    n.Conditional,
				onCriticalPath: n.OnCriticalPath,
			}
		}
	}
	return a
}

func (a *LiveResolverAdapter) ensureNodeLocked(name string, phase int) *liveNodeState {
	if st, ok := a.nodes[name]; ok {
		return st
	}
	st := &liveNodeState{
		id:     name,
		label:  name,
		kind:   "resolver",
		phase:  max(phase, 1),
		status: "pending",
	}
	a.nodes[name] = st
	return st
}

// Updates returns the read-only update channel to pass to kvx.WithOutputUpdates.
func (a *LiveResolverAdapter) Updates() <-chan any {
	return a.pub.Channel()
}

// InitialSnapshot returns the initial snapshot to pass to kvx before execution begins.
func (a *LiveResolverAdapter) InitialSnapshot() any {
	return a.Snapshot()
}

// Snapshot returns a thread-safe deep copy of the current live resolver view.
func (a *LiveResolverAdapter) Snapshot() any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return buildSnapshotsFromNodes(a.opts, a.startedAt, a.nodes, nil, time.Now())
}

func (a *LiveResolverAdapter) nextSnapshotLocked(now time.Time) (uint64, any) {
	return a.pub.NextSeq(), buildSnapshotsFromNodes(a.opts, a.startedAt, a.nodes, nil, now)
}

// Start launches the background elapsed-time refresh ticker. Idempotent.
func (a *LiveResolverAdapter) Start() {
	a.ticker.start(a.opts.TickInterval, func(now time.Time) {
		a.mu.Lock()
		hasRunning := false
		for _, st := range a.nodes {
			if st.status == "running" {
				hasRunning = true
				break
			}
		}
		var seq uint64
		var snap any
		if hasRunning {
			seq, snap = a.nextSnapshotLocked(now)
		}
		a.mu.Unlock()
		if snap != nil {
			a.pub.PublishSeq(seq, snap)
		}
	})
}

// Stop halts the background ticker goroutine and waits for it to exit. Idempotent.
func (a *LiveResolverAdapter) Stop() {
	a.ticker.stop()
}

// Finish stops the ticker, delivers finalPayload (replacing any pending
// intermediate snapshot), and closes the updates channel cleanly.
func (a *LiveResolverAdapter) Finish(finalPayload any) {
	a.Stop()
	a.mu.Lock()
	if finalPayload != nil {
		a.pub.Publish(finalPayload)
	}
	a.pub.Close()
	a.mu.Unlock()
}

// Close stops the ticker and closes the updates channel without publishing a
// final payload.
func (a *LiveResolverAdapter) Close() {
	a.Stop()
	a.pub.Close()
}

// FinalResolverGraphView builds a completed resolver x-kvx-graph View with a
// terminal summary node using this adapter's title, timing, redaction fallback,
// and Where filter (used when a workflow fails during its preceding resolver phase).
func (a *LiveActionAdapter) FinalResolverGraphView(
	graph *resolver.Graph,
	execCtx *resolver.Context,
	redactedValues map[string]any,
	execOpts ExecutionOptions,
) (*View, error) {
	a.mu.Lock()
	startedAt := a.startedAt
	a.mu.Unlock()
	return buildFinalResolverGraphView(graph, execCtx, redactedValues, execOpts, a.opts, time.Since(startedAt))
}

func buildFinalResolverGraphView(
	graph *resolver.Graph,
	execCtx *resolver.Context,
	redactedValues map[string]any,
	execOpts ExecutionOptions,
	opts LiveOptions,
	elapsedDur time.Duration,
) (*View, error) {
	if execOpts.RedactString == nil {
		execOpts.RedactString = opts.RedactString
	}
	view := FromResolverExecution(graph, execCtx, redactedValues, execOpts)
	elapsed := format.Duration(max(elapsedDur, 0))

	maxPhase := 0
	totalNodes := len(view.Nodes)
	succeededCount := 0
	failedCount := 0
	for _, n := range view.Nodes {
		if n.Phase > maxPhase {
			maxPhase = n.Phase
		}
		switch n.Status {
		case "succeeded":
			succeededCount++
		case "failed":
			failedCount++
		}
	}

	overall := "succeeded"
	label := "Resolvers Complete"
	if failedCount > 0 {
		overall = "failed"
		label = "Resolvers Failed"
	}

	if opts.Title != "" {
		view.Title = fmt.Sprintf("%s (%s · %s)", opts.Title, overall, elapsed)
	}
	if view.Summary == nil {
		view.Summary = make(map[string]any)
	}
	view.Summary["status"] = overall
	view.Summary["duration"] = elapsed

	var countPart string
	if failedCount > 0 {
		countPart = fmt.Sprintf("%d failed", failedCount)
	} else if totalNodes > 0 {
		countPart = fmt.Sprintf("%d/%d succeeded", succeededCount, totalNodes)
	}
	view.Nodes = append(view.Nodes, Node{
		ID:       uniqueNodeID(view.Nodes, "__summary"),
		Label:    label,
		Kind:     "summary",
		Phase:    maxPhase + 1,
		Status:   overall,
		Duration: elapsed,
		Subtitle: joinNonEmpty(" · ", elapsed, countPart),
	})

	if opts.Where != "" {
		return FilterWhere(view, opts.Where)
	}
	return view, nil
}

// FinalGraphView builds the completed resolver x-kvx-graph View with a
// terminal summary node and applies any configured Where filter.
func (a *LiveResolverAdapter) FinalGraphView(
	execCtx *resolver.Context,
	redactedValues map[string]any,
	execOpts ExecutionOptions,
) (*View, error) {
	a.mu.Lock()
	startedAt := a.startedAt
	a.mu.Unlock()
	return buildFinalResolverGraphView(a.graph, execCtx, redactedValues, execOpts, a.opts, time.Since(startedAt))
}

// OnPhaseStart marks all resolvers in phaseNum as running.
func (a *LiveResolverAdapter) OnPhaseStart(phaseNum int, resolverNames []string) {
	now := time.Now()
	a.mu.Lock()
	a.currentPhase = phaseNum
	for _, name := range resolverNames {
		st := a.ensureNodeLocked(name, phaseNum)
		st.status = "running"
		st.startedAt = now
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnResolverComplete marks resolverName as succeeded with elapsed duration.
func (a *LiveResolverAdapter) OnResolverComplete(resolverName string, elapsed time.Duration) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureNodeLocked(resolverName, max(a.currentPhase, 1))
	st.status = "succeeded"
	st.duration = elapsed
	st.hasDuration = true
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnResolverFailed marks resolverName as failed without exposing raw error
// text before post-execution sensitive-value redaction runs.
func (a *LiveResolverAdapter) OnResolverFailed(resolverName string, _ error) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureNodeLocked(resolverName, max(a.currentPhase, 1))
	st.status = "failed"
	if !st.startedAt.IsZero() {
		st.duration = now.Sub(st.startedAt)
		st.hasDuration = true
	}
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// OnResolverSkipped marks resolverName as skipped.
func (a *LiveResolverAdapter) OnResolverSkipped(resolverName string) {
	now := time.Now()
	a.mu.Lock()
	st := a.ensureNodeLocked(resolverName, max(a.currentPhase, 1))
	st.status = "skipped"
	st.skipReason = "condition"
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// Compile-time check that LiveResolverAdapter implements resolver.ProgressCallback.
var _ resolver.ProgressCallback = (*LiveResolverAdapter)(nil)
