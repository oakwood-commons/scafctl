// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"errors"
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
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
)

const (
	// DefaultLiveTickInterval is the elapsed-time refresh cadence while a run
	// has active work or a preview-backed pipeline remains in flight.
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
	// sensitive output values from live and final resolver items and structured
	// workflow outputs.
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

	// ValidationWarn classifies validation-only resolver callback failures as
	// warnings rather than failures while resolvers are in flight in LiveActionAdapter.
	ValidationWarn bool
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
	stage            string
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
		if s.provider != "" {
			parts = append(parts, s.provider)
		} else if s.nodeType != "" {
			parts = append(parts, s.nodeType)
		}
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
			parts = append(parts, truncateInline(lastLine))
		}
	default:
		if d := s.effectiveDuration(now); d > 0 {
			parts = append(parts, format.Duration(d))
		} else if s.provider != "" {
			parts = append(parts, s.provider)
		}
		if s.status == "failed" && s.errText != "" {
			parts = append(parts, truncateInline(firstLine(s.errText)))
		} else if lastLine != "" {
			parts = append(parts, truncateInline(lastLine))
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

func truncateInline(s string) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= DefaultInlineSummaryMaxChars {
		return s
	}
	return string(runes[:DefaultInlineSummaryMaxChars-3]) + "..."
}

func countStatuses(nodes map[string]*liveNodeState) (total, succeeded, warning, running, failed, skipped, pending int) {
	total = len(nodes)
	for _, n := range nodes {
		switch n.status {
		case "succeeded":
			succeeded++
		case "warning":
			warning++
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
	return total, succeeded, warning, running, failed, skipped, pending
}

func overallLiveStatus(total, succeeded, warning, running, failed, skipped, pending int) string {
	if running > 0 {
		return "running"
	}
	if failed > 0 && pending == 0 {
		return "failed"
	}
	if total > 0 && pending == 0 && (succeeded+warning+skipped) == total {
		return "succeeded"
	}
	return "running"
}

func snapshotNodesFromState(
	nodes map[string]*liveNodeState,
	buffers map[string]*LineRingBuffer,
	now time.Time,
	minPhase int,
) []Node {
	graphNodes := make([]Node, 0, len(nodes))
	for _, st := range nodes {
		var outPreview, lastLine string
		if buf := buffers[st.id]; buf != nil {
			lines := buf.Lines()
			if len(lines) > 0 {
				outPreview = strings.Join(lines, "\n")
				for i := len(lines) - 1; i >= 0; i-- {
					if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
						lastLine = trimmed
						break
					}
				}
			}
		}
		durStr := ""
		if d := st.effectiveDuration(now); d > 0 {
			durStr = format.Duration(d)
		}
		graphNodes = append(graphNodes, Node{
			ID:               st.id,
			Label:            st.label,
			Kind:             st.kind,
			Phase:            max(st.phase, minPhase),
			Stage:            st.stage,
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
	return graphNodes
}

func buildSnapshotsFromNodes(
	opts LiveOptions,
	startedAt time.Time,
	nodes map[string]*liveNodeState,
	buffers map[string]*LineRingBuffer,
	now time.Time,
) *View {
	total, succeeded, warning, running, failed, skipped, pending := countStatuses(nodes)
	overall := overallLiveStatus(total, succeeded, warning, running, failed, skipped, pending)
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
	if warning > 0 {
		summary["warning"] = warning
	}

	graphNodes := snapshotNodesFromState(nodes, buffers, now, 1)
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

func uniqueNodeIDPrefer(nodes []Node, preferred, base string) string {
	if preferred == "" {
		return uniqueNodeID(nodes, base)
	}
	existing := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		existing[n.ID] = struct{}{}
	}
	if _, taken := existing[preferred]; !taken {
		return preferred
	}
	return uniqueNodeID(nodes, base)
}

func allocateStickyStageID(current, base string, taken map[string]struct{}) string {
	if current != "" {
		if _, collision := taken[current]; !collision {
			return current
		}
	} else if _, collision := taken[base]; !collision {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s_%d", base, i)
		if _, collision := taken[cand]; !collision {
			return cand
		}
	}
}

func isValidationOnlyResolverError(err error) bool {
	if err == nil {
		return false
	}
	var aggVal *resolver.AggregatedValidationError
	if errors.As(err, &aggVal) {
		return true
	}
	var execErr *resolver.ExecutionError
	if errors.As(err, &execErr) {
		return execErr.Phase == "validate"
	}
	return false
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

func joinSubtitleParts(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

type liveResolverItemState struct {
	name        string
	phase       int
	status      string
	startedAt   time.Time
	duration    time.Duration
	hasDuration bool
	value       any
	hasValue    bool
	errText     string
}

func (s *liveResolverItemState) effectiveDuration(now time.Time) time.Duration {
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
	finallyPhases     int
	actionGraph       *action.Graph
	actionLoaded      bool
	nodes             map[string]*liveNodeState
	buffers           map[string]*LineRingBuffer
	lastStreamPublish time.Time

	hasResolvers         bool
	resolverStageID      string
	resolverStartedAt    time.Time
	resolverCompletedAt  time.Time
	resolverCurrentPhase int
	resolverItems        map[string]*liveResolverItemState
	resolverStageError   string

	hasWorkflowPreview bool
	previewOutputCount int
	previewActions     []inspect.WorkflowGraphNode
	previewForEach     map[string]bool
	terminalStageID    string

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

func (a *LiveActionAdapter) phaseOffsetLocked() int {
	if a.hasResolvers {
		return 1
	}
	return 0
}

func (a *LiveActionAdapter) recomputeResolverStageIDLocked() {
	taken := make(map[string]struct{}, len(a.nodes))
	for id := range a.nodes {
		taken[id] = struct{}{}
	}
	for _, pn := range a.previewActions {
		taken[pn.Name] = struct{}{}
	}
	if a.hasResolvers {
		a.resolverStageID = allocateStickyStageID(a.resolverStageID, "__resolvers", taken)
		taken[a.resolverStageID] = struct{}{}
	} else {
		a.resolverStageID = ""
	}
	if a.hasWorkflowPreview {
		termBase := "__summary"
		if a.previewOutputCount > 0 {
			termBase = "__outputs"
		}
		a.terminalStageID = allocateStickyStageID(a.terminalStageID, termBase, taken)
	} else {
		a.terminalStageID = ""
	}
}

func (a *LiveActionAdapter) enableResolversLocked() {
	if a.hasResolvers {
		return
	}
	a.hasResolvers = true
	if a.resolverItems == nil {
		a.resolverItems = make(map[string]*liveResolverItemState)
	}
	for _, st := range a.nodes {
		st.phase = max(st.phase, 1) + 1
	}
	a.recomputeResolverStageIDLocked()
}

func buildExpansionMaps(nodes []Node, emptyForEach map[string]bool) (expansions map[string][]string, presentIDs map[string]bool) {
	expansions = make(map[string][]string)
	presentIDs = make(map[string]bool, len(nodes))
	for _, n := range nodes {
		presentIDs[n.ID] = true
		if n.ForEachFrom != "" {
			expansions[n.ForEachFrom] = append(expansions[n.ForEachFrom], n.ID)
		}
	}
	for name := range emptyForEach {
		presentIDs[name] = true
	}
	return expansions, presentIDs
}

func reconcilePreviewDeps(runtimeDeps, previewDeps []string, expansions map[string][]string, presentIDs map[string]bool) []string {
	if len(runtimeDeps) == 0 && len(previewDeps) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(runtimeDeps))
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, exists := seen[id]; !exists {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	resolveDep := func(dep string) {
		if iters := expansions[dep]; len(iters) > 0 {
			for _, iterID := range iters {
				add(iterID)
			}
		} else if presentIDs[dep] {
			add(dep)
		}
	}
	for _, dep := range runtimeDeps {
		resolveDep(dep)
	}
	for _, dep := range previewDeps {
		resolveDep(dep)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return out
}

func previewMaxMainPhase(previewActions []inspect.WorkflowGraphNode) int {
	maxMain := 0
	for _, pn := range previewActions {
		if pn.Section != "finally" && pn.Phase > maxMain {
			maxMain = pn.Phase
		}
	}
	return maxMain
}

func previewMaxFinallyPhase(previewActions []inspect.WorkflowGraphNode, previewMaxMain int) int {
	maxFin := 0
	for _, pn := range previewActions {
		if pn.Section == "finally" {
			finRel := max(pn.Phase-previewMaxMain, 1)
			if finRel > maxFin {
				maxFin = finRel
			}
		}
	}
	return maxFin
}

func actionGraphSectionPhaseCounts(graph *action.Graph) (mainPhases, finallyPhases int) {
	if graph == nil {
		return 0, 0
	}
	mainPhases = len(graph.ExecutionOrder)
	finallyPhases = len(graph.FinallyOrder)
	for _, act := range graph.Actions {
		if act == nil {
			continue
		}
		if act.Section == "finally" {
			if finallyPhases == 0 {
				finallyPhases = 1
			}
		} else if mainPhases == 0 {
			mainPhases = 1
		}
	}
	return mainPhases, finallyPhases
}

func resolveDisplayPhaseAndStage(
	n Node,
	offset int,
	runtimeMainPhases int,
	runtimeFinallyPhases int,
	previewMaxMain int,
	previewMaxFinally int,
	hasPreview bool,
	previewByName map[string]inspect.WorkflowGraphNode,
) (int, string) {
	dispPhase := offset + max(n.Phase, 1)
	stage := n.Stage
	if stage == "" {
		if n.Section == "finally" {
			finRel := max(n.Phase-runtimeMainPhases, 1)
			stage = action.WorkflowStageLabel("finally", finRel, max(runtimeFinallyPhases, finRel))
		} else {
			secPhase := max(n.Phase, 1)
			stage = action.WorkflowStageLabel("actions", secPhase, max(runtimeMainPhases, secPhase))
		}
	}
	if !hasPreview {
		return dispPhase, stage
	}
	origName := n.ForEachFrom
	if origName == "" {
		origName = n.ID
	}
	if pn, ok := previewByName[origName]; ok {
		pnStage := pn.Stage
		if pn.Section == "finally" {
			finRel := max(pn.Phase-previewMaxMain, 1)
			pnStage = action.WorkflowStageLabel("finally", finRel, max(previewMaxFinally, max(runtimeFinallyPhases, finRel)))
		} else if pnStage == "" {
			secPhase := max(pn.Phase, 1)
			pnStage = action.WorkflowStageLabel("actions", secPhase, max(previewMaxMain, secPhase))
		}
		return offset + max(pn.Phase, 1), pnStage
	}
	if n.Section == "finally" {
		finallyRel := max(n.Phase-runtimeMainPhases, 1)
		totalFin := max(previewMaxFinally, max(runtimeFinallyPhases, finallyRel))
		if previewMaxMain > 0 {
			return offset + previewMaxMain + finallyRel, action.WorkflowStageLabel("finally", finallyRel, totalFin)
		}
		return dispPhase, action.WorkflowStageLabel("finally", finallyRel, totalFin)
	}
	secPhase := max(n.Phase, 1)
	totalMain := max(previewMaxMain, max(runtimeMainPhases, secPhase))
	return dispPhase, action.WorkflowStageLabel("actions", secPhase, totalMain)
}

func (a *LiveActionAdapter) loadActionGraphLocked(graph *action.Graph) {
	a.actionGraph = graph
	a.actionLoaded = graph != nil
	a.nodes = make(map[string]*liveNodeState)
	a.currentPhase = 0
	a.inFinally = false
	if graph == nil {
		a.mainPhases = 0
		a.finallyPhases = 0
		a.recomputeResolverStageIDLocked()
		return
	}
	offset := a.phaseOffsetLocked()
	previewByName := make(map[string]inspect.WorkflowGraphNode, len(a.previewActions))
	for _, pn := range a.previewActions {
		previewByName[pn.Name] = pn
	}
	runtimeMainPhases, runtimeFinallyPhases := actionGraphSectionPhaseCounts(graph)
	previewMaxMain := previewMaxMainPhase(a.previewActions)
	previewMaxFinally := previewMaxFinallyPhase(a.previewActions, previewMaxMain)
	if a.hasWorkflowPreview && previewMaxMain > 0 {
		a.mainPhases = previewMaxMain
	} else {
		a.mainPhases = runtimeMainPhases
	}
	if a.hasWorkflowPreview && previewMaxFinally > runtimeFinallyPhases {
		a.finallyPhases = previewMaxFinally
	} else {
		a.finallyPhases = runtimeFinallyPhases
	}
	base := FromActionGraph(graph)

	seenPreviewNames := make(map[string]bool, len(base.Nodes))
	for _, n := range base.Nodes {
		origName := n.ForEachFrom
		if origName == "" {
			origName = n.ID
		}
		seenPreviewNames[origName] = true
	}

	emptyForEach := make(map[string]bool)
	if a.hasWorkflowPreview {
		for _, pn := range a.previewActions {
			if !seenPreviewNames[pn.Name] && a.previewForEach[pn.Name] {
				emptyForEach[pn.Name] = true
			}
		}
	}
	expansions, presentIDs := buildExpansionMaps(base.Nodes, emptyForEach)

	for _, n := range base.Nodes {
		status := n.Status
		if status == "" {
			status = "pending"
		}
		providerName := n.Provider
		if providerName == "" {
			if exp := graph.Actions[n.ID]; exp != nil && exp.Action != nil && exp.Call != "" {
				providerName = "call:" + exp.Call
			}
		}
		origName := n.ForEachFrom
		if origName == "" {
			origName = n.ID
		}
		dispPhase, stage := resolveDisplayPhaseAndStage(
			n,
			offset,
			runtimeMainPhases,
			runtimeFinallyPhases,
			previewMaxMain,
			previewMaxFinally,
			a.hasWorkflowPreview,
			previewByName,
		)
		deps := slices.Clone(n.DependsOn)
		crossRefs := slices.Clone(n.CrossSectionRefs)
		if a.hasWorkflowPreview {
			if pn, ok := previewByName[origName]; ok {
				deps = reconcilePreviewDeps(n.DependsOn, pn.SameSectionDeps, expansions, presentIDs)
				crossRefs = reconcilePreviewDeps(n.CrossSectionRefs, pn.CrossSectionRefs, expansions, presentIDs)
			}
		}
		a.nodes[n.ID] = &liveNodeState{
			id:               n.ID,
			label:            n.Label,
			kind:             n.Kind,
			phase:            dispPhase,
			stage:            stage,
			dependsOn:        deps,
			status:           status,
			provider:         providerName,
			section:          n.Section,
			conditional:      n.Conditional,
			crossSectionRefs: crossRefs,
			forEachFrom:      n.ForEachFrom,
		}
	}

	if a.hasWorkflowPreview {
		for _, pn := range a.previewActions {
			if !emptyForEach[pn.Name] {
				continue
			}
			kind := "action"
			stage := pn.Stage
			if pn.Section == "finally" {
				kind = "finally"
				finRel := max(pn.Phase-previewMaxMain, 1)
				stage = action.WorkflowStageLabel("finally", finRel, max(a.finallyPhases, finRel))
			} else if stage == "" {
				secPhase := max(pn.Phase, 1)
				stage = action.WorkflowStageLabel("actions", secPhase, max(a.mainPhases, secPhase))
			}
			a.nodes[pn.Name] = &liveNodeState{
				id:               pn.Name,
				label:            pn.Name,
				kind:             kind,
				phase:            offset + max(pn.Phase, 1),
				stage:            stage,
				dependsOn:        reconcilePreviewDeps(nil, pn.SameSectionDeps, expansions, presentIDs),
				status:           "skipped",
				skipReason:       "empty forEach",
				provider:         pn.Provider,
				section:          pn.Section,
				conditional:      pn.Conditional,
				crossSectionRefs: reconcilePreviewDeps(nil, pn.CrossSectionRefs, expansions, presentIDs),
			}
		}
	}
	a.recomputeResolverStageIDLocked()
}

// SetResolverGraph seeds the Phase-1 Resolvers stage node with pending resolver
// items before actions begin. When graph is nil or empty, no resolver stage is
// added and action phases remain 1-indexed.
func (a *LiveActionAdapter) SetResolverGraph(graph *resolver.Graph) {
	if graph == nil {
		return
	}
	base := FromResolverGraph(graph)
	if len(base.Nodes) == 0 {
		return
	}
	a.mu.Lock()
	a.enableResolversLocked()
	a.resolverStartedAt = time.Time{}
	a.resolverCompletedAt = time.Time{}
	a.resolverCurrentPhase = 0
	a.resolverStageError = ""
	a.resolverItems = make(map[string]*liveResolverItemState, len(base.Nodes))
	for _, n := range base.Nodes {
		a.resolverItems[n.ID] = &liveResolverItemState{
			name:   n.ID,
			phase:  max(n.Phase, 1),
			status: "pending",
		}
	}
	a.recomputeResolverStageIDLocked()
	a.mu.Unlock()
}

// SetWorkflowPreview pre-seeds pending workflow action, finally, and terminal
// bookend nodes from static analysis so the full pipeline DAG renders with
// stable stage count and layout orientation from frame 0 through completion.
func (a *LiveActionAdapter) SetWorkflowPreview(wf *action.Workflow) {
	preview := inspect.BuildWorkflowGraphFromWorkflow(wf)
	forEachSet := make(map[string]bool)
	outCount := 0
	if wf != nil {
		outCount = len(wf.Outputs)
		for name, act := range wf.Actions {
			if act != nil && act.ForEach != nil {
				forEachSet[name] = true
			}
		}
		for name, act := range wf.Finally {
			if act != nil && act.ForEach != nil {
				forEachSet[name] = true
			}
		}
	}
	a.mu.Lock()
	offset := a.phaseOffsetLocked()
	a.actionLoaded = false
	a.hasWorkflowPreview = wf != nil
	a.previewOutputCount = outCount
	a.previewActions = slices.Clone(preview.Actions)
	a.previewForEach = forEachSet
	a.nodes = make(map[string]*liveNodeState, len(preview.Actions))
	maxMain := previewMaxMainPhase(preview.Actions)
	maxFinally := previewMaxFinallyPhase(preview.Actions, maxMain)
	for _, node := range preview.Actions {
		kind := "action"
		if node.Section == "finally" {
			kind = "finally"
		}
		a.nodes[node.Name] = &liveNodeState{
			id:               node.Name,
			label:            node.Name,
			kind:             kind,
			phase:            offset + max(node.Phase, 1),
			stage:            node.Stage,
			dependsOn:        slices.Clone(node.SameSectionDeps),
			status:           "pending",
			provider:         node.Provider,
			section:          node.Section,
			conditional:      node.Conditional,
			crossSectionRefs: slices.Clone(node.CrossSectionRefs),
		}
	}
	a.mainPhases = maxMain
	a.finallyPhases = maxFinally
	a.recomputeResolverStageIDLocked()
	a.mu.Unlock()
}

// SetResolverResults enriches the Phase-1 Resolvers stage node with post-run
// execution statuses, durations, redacted values, and scrubbed validation
// diagnostics immediately after resolver execution finishes.
func (a *LiveActionAdapter) SetResolverResults(
	resGraph *resolver.Graph,
	execCtx *resolver.Context,
	redactedValues map[string]any,
	execOpts ExecutionOptions,
) {
	now := time.Now()
	a.mu.Lock()
	a.applyResolverResultsLocked(resGraph, execCtx, redactedValues, execOpts, now, false)
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

func (a *LiveActionAdapter) applyResolverResultsLocked(
	resGraph *resolver.Graph,
	execCtx *resolver.Context,
	redactedValues map[string]any,
	execOpts ExecutionOptions,
	now time.Time,
	terminalFailure bool,
) {
	if execOpts.RedactString == nil {
		execOpts.RedactString = a.opts.RedactString
	}
	if a.opts.ValidationWarn {
		execOpts.ValidationWarn = true
	}
	execView := FromResolverExecution(resGraph, execCtx, redactedValues, execOpts)
	if len(execView.Nodes) > 0 {
		a.enableResolversLocked()
	}
	if a.hasResolvers {
		a.resolverCompletedAt = now
	}
	for _, n := range execView.Nodes {
		it := a.ensureResolverItemLocked(n.ID, n.Phase)
		it.phase = max(n.Phase, 1)
		switch {
		case n.Status != "":
			it.status = n.Status
		case terminalFailure && it.status == "running":
			it.status = "failed"
			if !it.hasDuration && !it.startedAt.IsZero() {
				it.duration = max(now.Sub(it.startedAt), 0)
				it.hasDuration = true
			}
		case terminalFailure && it.status == "pending":
			it.status = "skipped"
		}
		if execCtx != nil {
			if res, ok := execCtx.GetResult(n.ID); ok && res != nil && res.TotalDuration > 0 {
				it.duration = res.TotalDuration
				it.hasDuration = true
			}
		}
		if _, hasVal := redactedValues[n.ID]; hasVal {
			val := n.Value
			if val != nil && a.opts.RedactValue != nil {
				val = a.opts.RedactValue(val)
			}
			it.value = val
			it.hasValue = true
		} else {
			it.value = nil
			it.hasValue = false
		}
		it.errText = n.Error
	}
	if terminalFailure {
		for _, it := range a.resolverItems {
			switch it.status {
			case "running":
				it.status = "failed"
				if !it.hasDuration && !it.startedAt.IsZero() {
					it.duration = max(now.Sub(it.startedAt), 0)
					it.hasDuration = true
				}
			case "pending":
				it.status = "skipped"
			}
		}
	}
}

// LoadActionGraph updates the action nodes in-place from the built action
// execution graph (expanding forEach iterations and applying WhenSkipped
// statuses while preserving any Phase-1 Resolvers stage intact) and publishes
// an immediate snapshot.
func (a *LiveActionAdapter) LoadActionGraph(graph *action.Graph) {
	now := time.Now()
	a.mu.Lock()
	if a.hasResolvers && a.resolverCompletedAt.IsZero() {
		a.resolverCompletedAt = now
	}
	a.loadActionGraphLocked(graph)
	seq, snap := a.nextSnapshotLocked(now)
	a.mu.Unlock()
	a.pub.PublishSeq(seq, snap)
}

// ResolverCallback returns a resolver.ProgressCallback that streams resolver
// phase progress into the Phase-1 Resolvers stage node before actions execute.
func (a *LiveActionAdapter) ResolverCallback() resolver.ProgressCallback {
	return &liveActionResolverBridge{parent: a}
}

type liveActionResolverBridge struct {
	parent *LiveActionAdapter
}

func (b *liveActionResolverBridge) OnPhaseStart(phaseNum int, resolverNames []string) {
	now := time.Now()
	b.parent.mu.Lock()
	b.parent.enableResolversLocked()
	if b.parent.resolverStartedAt.IsZero() {
		b.parent.resolverStartedAt = now
	}
	b.parent.resolverCompletedAt = time.Time{}
	b.parent.resolverCurrentPhase = phaseNum
	for _, name := range resolverNames {
		st := b.parent.ensureResolverItemLocked(name, phaseNum)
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
	if b.parent.resolverStartedAt.IsZero() {
		b.parent.resolverStartedAt = now
	}
	st := b.parent.ensureResolverItemLocked(resolverName, max(b.parent.resolverCurrentPhase, 1))
	st.status = "succeeded"
	st.duration = elapsed
	st.hasDuration = true
	b.parent.maybeMarkResolversCompletedLocked(now)
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (b *liveActionResolverBridge) OnResolverFailed(resolverName string, err error) {
	now := time.Now()
	b.parent.mu.Lock()
	if b.parent.resolverStartedAt.IsZero() {
		b.parent.resolverStartedAt = now
	}
	st := b.parent.ensureResolverItemLocked(resolverName, max(b.parent.resolverCurrentPhase, 1))
	if b.parent.opts.ValidationWarn && isValidationOnlyResolverError(err) {
		st.status = "warning"
	} else {
		st.status = "failed"
	}
	if !st.startedAt.IsZero() {
		st.duration = max(now.Sub(st.startedAt), 0)
		st.hasDuration = true
	}
	// Omit raw error text while resolvers are still in flight so sensitive
	// resolver values cannot surface before post-execution redaction runs.
	b.parent.maybeMarkResolversCompletedLocked(now)
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (b *liveActionResolverBridge) OnResolverSkipped(resolverName string) {
	now := time.Now()
	b.parent.mu.Lock()
	if b.parent.resolverStartedAt.IsZero() {
		b.parent.resolverStartedAt = now
	}
	st := b.parent.ensureResolverItemLocked(resolverName, max(b.parent.resolverCurrentPhase, 1))
	st.status = "skipped"
	b.parent.maybeMarkResolversCompletedLocked(now)
	seq, snap := b.parent.nextSnapshotLocked(now)
	b.parent.mu.Unlock()
	b.parent.pub.PublishSeq(seq, snap)
}

func (a *LiveActionAdapter) maybeMarkResolversCompletedLocked(now time.Time) {
	if !a.hasResolvers || len(a.resolverItems) == 0 {
		return
	}
	for _, it := range a.resolverItems {
		if it.status == "pending" || it.status == "running" {
			return
		}
	}
	if a.resolverCompletedAt.IsZero() {
		a.resolverCompletedAt = now
	}
}

func (a *LiveActionAdapter) ensureResolverItemLocked(name string, phase int) *liveResolverItemState {
	a.enableResolversLocked()
	if st, ok := a.resolverItems[name]; ok {
		return st
	}
	st := &liveResolverItemState{
		name:   name,
		phase:  max(phase, 1),
		status: "pending",
	}
	a.resolverItems[name] = st
	return st
}

func (a *LiveActionAdapter) refreshFinallyStagesLocked() {
	if a.finallyPhases <= 1 {
		return
	}
	offset := a.phaseOffsetLocked()
	for _, st := range a.nodes {
		if st.section == "finally" {
			finRel := max(st.phase-offset-a.mainPhases, 1)
			st.stage = action.WorkflowStageLabel("finally", finRel, a.finallyPhases)
		}
	}
}

func (a *LiveActionAdapter) ensureActionNodeLocked(name string) *liveNodeState {
	if st, ok := a.nodes[name]; ok {
		return st
	}
	offset := a.phaseOffsetLocked()
	phase := max(a.currentPhase, offset+1)
	section := "actions"
	kind := "action"
	var stage string
	if a.inFinally {
		section = "finally"
		kind = "finally"
		if phase <= offset+a.mainPhases {
			phase = offset + a.mainPhases + 1
		}
		finRel := max(phase-offset-a.mainPhases, 1)
		if !a.hasWorkflowPreview && finRel > a.finallyPhases {
			a.finallyPhases = finRel
		}
		stage = action.WorkflowStageLabel("finally", finRel, max(a.finallyPhases, finRel))
	} else {
		secPhase := max(phase-offset, 1)
		if !a.hasWorkflowPreview && secPhase > a.mainPhases {
			a.mainPhases = secPhase
		}
		stage = action.WorkflowStageLabel("actions", secPhase, max(a.mainPhases, secPhase))
	}
	st := &liveNodeState{
		id:      name,
		label:   name,
		kind:    kind,
		phase:   phase,
		stage:   stage,
		status:  "pending",
		section: section,
	}
	a.nodes[name] = st
	if a.inFinally && !a.hasWorkflowPreview {
		a.refreshFinallyStagesLocked()
	}
	a.recomputeResolverStageIDLocked()
	return st
}

func (a *LiveActionAdapter) buildResolverStageNodeLocked(now time.Time) Node {
	ordered := make([]*liveResolverItemState, 0, len(a.resolverItems))
	for _, it := range a.resolverItems {
		ordered = append(ordered, it)
	}
	slices.SortFunc(ordered, func(x, y *liveResolverItemState) int {
		if x.phase != y.phase {
			return x.phase - y.phase
		}
		return strings.Compare(x.name, y.name)
	})

	items := make([]ResolverItem, 0, len(ordered))
	var resTotal, resSucceeded, resWarning, resRunning, resFailed, resSkipped, resPending int
	phaseMaxDur := make(map[int]time.Duration)
	for _, it := range ordered {
		resTotal++
		switch it.status {
		case "succeeded":
			resSucceeded++
		case "warning":
			resWarning++
		case "running":
			resRunning++
		case "failed":
			resFailed++
		case "skipped":
			resSkipped++
		default:
			resPending++
		}
		d := it.effectiveDuration(now)
		if d > phaseMaxDur[it.phase] {
			phaseMaxDur[it.phase] = d
		}
		durStr := ""
		if d > 0 {
			durStr = format.Duration(d)
		}
		errText := it.errText
		if errText != "" && a.opts.RedactString != nil {
			errText = a.opts.RedactString(errText)
		}
		ri := ResolverItem{
			Name:     it.name,
			Phase:    max(it.phase, 1),
			Status:   it.status,
			Duration: durStr,
			Error:    errText,
		}
		if it.hasValue {
			val := it.value
			if val != nil && a.opts.RedactValue != nil {
				val = a.opts.RedactValue(val)
			}
			ri.Value = val
		}
		items = append(items, ri)
	}

	var sumPhaseMax time.Duration
	for _, d := range phaseMaxDur {
		sumPhaseMax += d
	}
	var wallDur time.Duration
	if !a.resolverStartedAt.IsZero() {
		end := now
		if !a.resolverCompletedAt.IsZero() {
			end = a.resolverCompletedAt
		}
		wallDur = max(end.Sub(a.resolverStartedAt), 0)
	}
	stageDur := max(wallDur, sumPhaseMax)

	var stageStatus string
	switch {
	case a.resolverStageError != "":
		stageStatus = "failed"
	case resRunning > 0:
		stageStatus = "running"
	case resFailed > 0 && (resPending == 0 || a.actionLoaded):
		stageStatus = "failed"
	case resWarning > 0 && (resPending == 0 || a.actionLoaded):
		stageStatus = "warning"
	case resTotal > 0 && resPending == 0:
		if resSkipped == resTotal {
			stageStatus = "skipped"
		} else {
			stageStatus = "succeeded"
		}
	case resSucceeded+resWarning+resSkipped+resFailed > 0:
		stageStatus = "running"
	default:
		stageStatus = "pending"
	}

	stageDurStr := ""
	if stageDur > 0 && stageStatus != "pending" {
		stageDurStr = format.Duration(stageDur)
	}

	stageErr := a.resolverStageError
	if stageErr != "" && a.opts.RedactString != nil {
		stageErr = a.opts.RedactString(stageErr)
	}

	var stageSubtitle string
	switch stageStatus {
	case "pending":
		if resTotal == 1 {
			stageSubtitle = "1 resolver"
		} else {
			stageSubtitle = fmt.Sprintf("%d resolvers", resTotal)
		}
	case "running":
		stageSubtitle = joinSubtitleParts(fmt.Sprintf("%d/%d succeeded", resSucceeded, resTotal), stageDurStr)
	case "failed":
		if resFailed > 0 {
			stageSubtitle = joinSubtitleParts(fmt.Sprintf("%d failed", resFailed), stageDurStr)
		} else {
			errPreview := ""
			if stageErr != "" {
				errPreview = truncateInline(firstLine(stageErr))
			}
			stageSubtitle = joinSubtitleParts(stageDurStr, errPreview)
		}
	case "warning":
		countPart := fmt.Sprintf("%d/%d (%d warning)", resSucceeded, resTotal, resWarning)
		stageSubtitle = joinSubtitleParts(countPart, stageDurStr)
	case "skipped":
		stageSubtitle = joinSubtitleParts(fmt.Sprintf("%d/%d skipped", resSkipped, resTotal), stageDurStr)
	default:
		countPart := fmt.Sprintf("%d/%d", resSucceeded, resTotal)
		if resSkipped > 0 {
			countPart = fmt.Sprintf("%d/%d (%d skipped)", resSucceeded, resTotal, resSkipped)
		}
		stageSubtitle = joinSubtitleParts(countPart, stageDurStr)
	}

	stageID := a.resolverStageID
	if stageID == "" {
		stageID = "__resolvers"
	}
	return Node{
		ID:        stageID,
		Label:     "Resolvers",
		Kind:      "resolvers",
		Phase:     1,
		Stage:     "Resolvers",
		Status:    stageStatus,
		Duration:  stageDurStr,
		Subtitle:  stageSubtitle,
		Error:     stageErr,
		Resolvers: items,
	}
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

func (a *LiveActionAdapter) appendPreviewTerminalNodeLocked(nodes []Node) []Node {
	if !a.hasWorkflowPreview {
		return nodes
	}
	maxPhase := 0
	for _, n := range nodes {
		if n.Phase > maxPhase {
			maxPhase = n.Phase
		}
	}
	if a.previewOutputCount > 0 {
		countLabel := fmt.Sprintf("%d outputs", a.previewOutputCount)
		if a.previewOutputCount == 1 {
			countLabel = "1 output"
		}
		return append(nodes, Node{
			ID:       uniqueNodeIDPrefer(nodes, a.terminalStageID, "__outputs"),
			Label:    "Outputs",
			Kind:     "outputs",
			Phase:    maxPhase + 1,
			Stage:    "Outputs",
			Status:   "pending",
			Subtitle: countLabel,
		})
	}
	return append(nodes, Node{
		ID:     uniqueNodeIDPrefer(nodes, a.terminalStageID, "__summary"),
		Label:  "Summary",
		Kind:   "summary",
		Phase:  maxPhase + 1,
		Stage:  "Summary",
		Status: "pending",
	})
}

func (a *LiveActionAdapter) buildSnapshotLocked(now time.Time) any {
	if !a.hasResolvers && !a.hasWorkflowPreview {
		return buildSnapshotsFromNodes(a.opts, a.startedAt, a.nodes, a.buffers, now)
	}

	total, succeeded, warning, running, failed, skipped, pending := countStatuses(a.nodes)
	var resNode Node
	if a.hasResolvers {
		resNode = a.buildResolverStageNodeLocked(now)
		total++
		switch resNode.Status {
		case "succeeded":
			succeeded++
		case "warning":
			warning++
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

	overall := overallLiveStatus(total, succeeded, warning, running, failed, skipped, pending)
	if a.hasWorkflowPreview || (a.hasResolvers && !a.actionLoaded && overall == "succeeded") {
		overall = "running"
	}
	elapsed := format.Duration(max(now.Sub(a.startedAt), 0))
	title := fmt.Sprintf("%s (%s · %s)", a.opts.Title, overall, elapsed)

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
	if warning > 0 {
		summary["warning"] = warning
	}

	minActionPhase := 1
	if a.hasResolvers {
		minActionPhase = 2
	}
	actionNodes := snapshotNodesFromState(a.nodes, a.buffers, now, minActionPhase)
	var graphNodes []Node
	if a.hasResolvers {
		resNode.ID = uniqueNodeIDPrefer(actionNodes, a.resolverStageID, "__resolvers")
		graphNodes = slices.Concat([]Node{resNode}, actionNodes)
	} else {
		graphNodes = actionNodes
	}
	graphNodes = a.appendPreviewTerminalNodeLocked(graphNodes)

	view := &View{
		Title:   title,
		Nodes:   graphNodes,
		Summary: summary,
	}
	if a.opts.Where != "" {
		if filtered, err := FilterWhere(view, a.opts.Where); err == nil {
			return filtered
		}
	}
	return view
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

func (a *LiveActionAdapter) hasRunningWorkLocked() bool {
	if a.hasWorkflowPreview || (a.hasResolvers && !a.actionLoaded && !a.resolverStartedAt.IsZero()) {
		return true
	}
	for _, st := range a.nodes {
		if st.status == "running" {
			return true
		}
	}
	for _, it := range a.resolverItems {
		if it.status == "running" {
			return true
		}
	}
	return false
}

// Start launches the background elapsed-time refresh ticker. Idempotent.
func (a *LiveActionAdapter) Start() {
	a.ticker.start(a.opts.TickInterval, func(now time.Time) {
		a.mu.Lock()
		hasRunning := a.hasRunningWorkLocked()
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
// per-action output previews, any completed Phase-1 Resolvers stage, and
// redacted workflow outputs in Summary.
func (a *LiveActionAdapter) FinalGraphView(result *action.ExecutionResult) (*View, error) {
	now := time.Now()
	a.mu.Lock()
	graph := a.actionGraph
	if result != nil && result.Graph != nil {
		graph = result.Graph
	}
	buffers := maps.Clone(a.buffers)
	var liveStates map[string]liveNodeState
	if graph == nil && !a.hasWorkflowPreview && len(a.nodes) > 0 {
		liveStates = make(map[string]liveNodeState, len(a.nodes))
		for id, st := range a.nodes {
			if st != nil {
				liveStates[id] = *st
			}
		}
	}
	hasResolvers := a.hasResolvers
	hasWorkflowPreview := a.hasWorkflowPreview
	previewActions := slices.Clone(a.previewActions)
	previewForEach := maps.Clone(a.previewForEach)
	resStageID := a.resolverStageID
	terminalStageID := a.terminalStageID
	offset := a.phaseOffsetLocked()
	startedAt := a.startedAt
	var resNode Node
	if hasResolvers {
		if a.resolverCompletedAt.IsZero() {
			a.resolverCompletedAt = now
		}
		resNode = a.buildResolverStageNodeLocked(now)
	}
	a.mu.Unlock()

	view := FromActionExecution(graph, result, a.opts.RedactString)

	var totalDur time.Duration
	if result != nil {
		totalDur = result.Duration()
		if hasResolvers {
			totalDur = max(now.Sub(startedAt), totalDur)
		}
	}
	dur := format.Duration(max(totalDur, 0))

	if a.opts.Title != "" {
		status := ""
		if result != nil {
			status = NormalizeStatus(string(result.FinalStatus))
		}
		if status != "" && result != nil {
			view.Title = fmt.Sprintf("%s (%s · %s)", a.opts.Title, status, dur)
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

	previewByName := make(map[string]inspect.WorkflowGraphNode, len(previewActions))
	for _, pn := range previewActions {
		previewByName[pn.Name] = pn
	}
	previewMaxMain := previewMaxMainPhase(previewActions)
	previewMaxFinally := previewMaxFinallyPhase(previewActions, previewMaxMain)
	runtimeMainPhases, runtimeFinallyPhases := actionGraphSectionPhaseCounts(graph)
	totalFinPhases := max(previewMaxFinally, runtimeFinallyPhases)
	totalMainPhases := max(previewMaxMain, runtimeMainPhases)
	seenPreviewNames := make(map[string]bool, len(view.Nodes))
	for _, n := range view.Nodes {
		origName := n.ForEachFrom
		if origName == "" {
			origName = n.ID
		}
		seenPreviewNames[origName] = true
	}
	emptyForEach := make(map[string]bool)
	if hasWorkflowPreview {
		for _, pn := range previewActions {
			if !seenPreviewNames[pn.Name] && previewForEach[pn.Name] {
				emptyForEach[pn.Name] = true
			}
		}
	}
	expansions, presentIDs := buildExpansionMaps(view.Nodes, emptyForEach)

	for i := range view.Nodes {
		n := &view.Nodes[i]
		if st, ok := liveStates[n.ID]; ok {
			n.Phase = max(st.phase, offset+1)
			if st.stage != "" {
				n.Stage = st.stage
			}
			if st.kind != "" {
				n.Kind = st.kind
			}
			if st.section != "" {
				n.Section = st.section
			}
		} else {
			n.Phase, n.Stage = resolveDisplayPhaseAndStage(
				*n,
				offset,
				runtimeMainPhases,
				runtimeFinallyPhases,
				previewMaxMain,
				previewMaxFinally,
				hasWorkflowPreview,
				previewByName,
			)
		}
		if hasWorkflowPreview {
			origName := n.ForEachFrom
			if origName == "" {
				origName = n.ID
			}
			if pn, ok := previewByName[origName]; ok {
				n.DependsOn = reconcilePreviewDeps(n.DependsOn, pn.SameSectionDeps, expansions, presentIDs)
				n.CrossSectionRefs = reconcilePreviewDeps(n.CrossSectionRefs, pn.CrossSectionRefs, expansions, presentIDs)
			}
		}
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

	if hasWorkflowPreview {
		for _, pn := range previewActions {
			if !emptyForEach[pn.Name] {
				continue
			}
			kind := "action"
			stage := pn.Stage
			if pn.Section == "finally" {
				kind = "finally"
				finRel := max(pn.Phase-previewMaxMain, 1)
				stage = action.WorkflowStageLabel("finally", finRel, max(totalFinPhases, finRel))
			} else if stage == "" {
				secPhase := max(pn.Phase, 1)
				stage = action.WorkflowStageLabel("actions", secPhase, max(totalMainPhases, secPhase))
			}
			skippedState := liveNodeState{
				status:     "skipped",
				skipReason: "empty forEach",
				section:    pn.Section,
			}
			view.Nodes = append(view.Nodes, Node{
				ID:               pn.Name,
				Label:            pn.Name,
				Kind:             kind,
				Phase:            offset + max(pn.Phase, 1),
				Stage:            stage,
				DependsOn:        reconcilePreviewDeps(nil, pn.SameSectionDeps, expansions, presentIDs),
				Status:           "skipped",
				Subtitle:         skippedState.buildSubtitle(now, ""),
				Provider:         pn.Provider,
				Section:          pn.Section,
				Conditional:      pn.Conditional,
				CrossSectionRefs: reconcilePreviewDeps(nil, pn.CrossSectionRefs, expansions, presentIDs),
			})
		}
	}
	sortNodes(view.Nodes)

	actionTotal := len(view.Nodes)
	actionSucceeded := 0
	actionFailed := 0
	actionSkipped := 0
	for _, n := range view.Nodes {
		switch n.Status {
		case "succeeded":
			actionSucceeded++
		case "failed":
			actionFailed++
		case "skipped":
			actionSkipped++
		}
	}

	if hasResolvers {
		resNode.ID = uniqueNodeIDPrefer(view.Nodes, resStageID, "__resolvers")
		if len(sensOutputVals) > 0 {
			resNode.Error = scrubSensitiveOutputs(resNode.Error)
			for i := range resNode.Resolvers {
				if resNode.Resolvers[i].Error != "" {
					resNode.Resolvers[i].Error = scrubSensitiveOutputs(resNode.Resolvers[i].Error)
				}
				if resNode.Resolvers[i].Value != nil {
					resNode.Resolvers[i].Value = redact.DisplayAny(resNode.Resolvers[i].Value, sensOutputVals, nil)
				}
			}
		}
		view.Nodes = slices.Concat([]Node{resNode}, view.Nodes)
	}

	if view.Summary == nil {
		view.Summary = make(map[string]any)
	}
	if hasWorkflowPreview && len(emptyForEach) > 0 {
		view.Summary["totalActions"] = actionTotal
	}
	if hasResolvers || (hasWorkflowPreview && len(emptyForEach) > 0) {
		if hasResolvers {
			view.Summary["totalResolvers"] = len(resNode.Resolvers)
		}
		if _, hasTP := view.Summary["totalPhases"]; hasTP {
			phaseSet := make(map[int]struct{}, len(view.Nodes))
			for _, n := range view.Nodes {
				phaseSet[n.Phase] = struct{}{}
			}
			view.Summary["totalPhases"] = len(phaseSet)
		}
	}
	if result != nil {
		overallStatus := NormalizeStatus(string(result.FinalStatus))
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
		for _, n := range view.Nodes {
			if n.Phase > maxPhase {
				maxPhase = n.Phase
			}
		}
		totalNodes := actionTotal
		succeededCount := actionSucceeded
		failedCount := actionFailed
		skippedCount := actionSkipped
		if totalNodes == 0 {
			totalNodes = len(view.Nodes)
			for _, n := range view.Nodes {
				switch n.Status {
				case "succeeded":
					succeededCount++
				case "failed":
					failedCount++
				case "skipped":
					skippedCount++
				}
			}
		}

		banner := FormatCompletionBanner(overallStatus, dur, succeededCount, failedCount, skippedCount)
		view.Banner = banner
		view.Summary["banner"] = banner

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
				ID:        uniqueNodeIDPrefer(view.Nodes, terminalStageID, "__outputs"),
				Label:     "Outputs",
				Kind:      "outputs",
				Phase:     maxPhase + 1,
				Stage:     "Outputs",
				Status:    overallStatus,
				RunStatus: banner,
				Duration:  dur,
				Subtitle:  joinSubtitleParts(subParts...),
				Outputs:   sortedOutputItems(outputs),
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
				ID:        uniqueNodeIDPrefer(view.Nodes, terminalStageID, "__summary"),
				Label:     label,
				Kind:      "summary",
				Phase:     maxPhase + 1,
				Stage:     "Summary",
				Status:    overallStatus,
				RunStatus: banner,
				Duration:  dur,
				Subtitle:  joinSubtitleParts(dur, countPart),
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
// index, which is converted to a 1-based display phase (offset past any
// Phase-1 Resolvers stage).
func (a *LiveActionAdapter) OnPhaseStart(phase int, actionNames []string) {
	now := time.Now()
	a.mu.Lock()
	offset := a.phaseOffsetLocked()
	oneBased := max(phase+1, 1)
	effPhase := offset + oneBased
	if a.inFinally {
		effPhase = offset + a.mainPhases + oneBased
		if !a.hasWorkflowPreview && oneBased > a.finallyPhases {
			a.finallyPhases = oneBased
		}
	} else if !a.hasWorkflowPreview && oneBased > a.mainPhases {
		a.mainPhases = oneBased
	}
	a.currentPhase = effPhase
	for _, name := range actionNames {
		_, existed := a.nodes[name]
		st := a.ensureActionNodeLocked(name)
		if !existed || !a.hasWorkflowPreview {
			st.phase = effPhase
			if st.section == "finally" {
				finRel := max(effPhase-offset-a.mainPhases, 1)
				st.stage = action.WorkflowStageLabel("finally", finRel, max(a.finallyPhases, finRel))
			} else {
				secPhase := max(effPhase-offset, 1)
				st.stage = action.WorkflowStageLabel("actions", secPhase, max(a.mainPhases, secPhase))
			}
		}
	}
	if a.inFinally && !a.hasWorkflowPreview {
		a.refreshFinallyStagesLocked()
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

// FinalWorkflowResolverFailureView builds a continuous workflow View when the
// preceding resolver phase fails: Phase 1 renders the failed Resolvers stage
// node (with scrubbed top-level and per-resolver error diagnostics), Phases
// 2..N preserve previewed workflow actions marked skipped due to resolver
// failure, and Phase N+1 appends the terminal Resolvers Failed summary node.
func (a *LiveActionAdapter) FinalWorkflowResolverFailureView(
	resGraph *resolver.Graph,
	execCtx *resolver.Context,
	redactedValues map[string]any,
	execOpts ExecutionOptions,
	topErr string,
) (*View, error) {
	now := time.Now()
	scrub := execOpts.RedactString
	if scrub == nil {
		scrub = a.opts.RedactString
	}
	scrubbedTopErr := strings.TrimSpace(topErr)
	if scrubbedTopErr != "" && scrub != nil {
		scrubbedTopErr = scrub(scrubbedTopErr)
	}

	a.mu.Lock()
	a.enableResolversLocked()
	a.applyResolverResultsLocked(resGraph, execCtx, redactedValues, execOpts, now, true)
	a.resolverStageError = scrubbedTopErr
	if a.resolverStageError == "" {
		// Ensure stage status is failed even if topErr was empty.
		hasFailedItem := false
		for _, it := range a.resolverItems {
			if it.status == "failed" {
				hasFailedItem = true
				break
			}
		}
		if !hasFailedItem {
			a.resolverStageError = "resolver execution failed"
		}
	}
	resNode := a.buildResolverStageNodeLocked(now)
	resNode.Status = "failed"

	actionNodes := make([]Node, 0, len(a.nodes))
	for _, st := range a.nodes {
		cp := *st
		cp.status = "skipped"
		cp.skipReason = "resolver failed"
		actionNodes = append(actionNodes, Node{
			ID:               cp.id,
			Label:            cp.label,
			Kind:             cp.kind,
			Phase:            max(cp.phase, 2),
			Stage:            cp.stage,
			DependsOn:        slices.Clone(cp.dependsOn),
			Status:           cp.status,
			Subtitle:         cp.buildSubtitle(now, ""),
			Provider:         cp.provider,
			Section:          cp.section,
			Conditional:      cp.conditional,
			CrossSectionRefs: slices.Clone(cp.crossSectionRefs),
			ForEachFrom:      cp.forEachFrom,
		})
	}
	startedAt := a.startedAt
	opts := a.opts
	resStageID := a.resolverStageID
	terminalStageID := a.terminalStageID
	a.mu.Unlock()

	sortNodes(actionNodes)
	resNode.ID = uniqueNodeIDPrefer(actionNodes, resStageID, "__resolvers")

	nodes := slices.Concat([]Node{resNode}, actionNodes)

	maxPhase := 1
	for _, n := range nodes {
		if n.Phase > maxPhase {
			maxPhase = n.Phase
		}
	}
	resFailed := 0
	for _, r := range resNode.Resolvers {
		if r.Status == "failed" {
			resFailed++
		}
	}

	elapsed := format.Duration(max(now.Sub(startedAt), 0))
	var countPart string
	if resFailed > 0 {
		countPart = fmt.Sprintf("%d failed", resFailed)
	}
	nodes = append(nodes, Node{
		ID:       uniqueNodeIDPrefer(nodes, terminalStageID, "__summary"),
		Label:    "Resolvers Failed",
		Kind:     "summary",
		Phase:    maxPhase + 1,
		Stage:    "Summary",
		Status:   "failed",
		Duration: elapsed,
		Subtitle: joinSubtitleParts(elapsed, countPart),
		Error:    scrubbedTopErr,
	})

	title := "Action Execution Graph"
	if opts.Title != "" {
		title = fmt.Sprintf("%s (failed · %s)", opts.Title, elapsed)
	}
	view := &View{
		Title: title,
		Nodes: nodes,
		Summary: map[string]any{
			"status":         "failed",
			"duration":       elapsed,
			"totalResolvers": len(resNode.Resolvers),
			"totalActions":   len(actionNodes),
		},
	}
	if opts.Where != "" {
		return FilterWhere(view, opts.Where)
	}
	return view, nil
}

// FinalResolverGraphView builds a completed resolver x-kvx-graph View with a
// terminal summary node using this adapter's title, timing, redaction fallback,
// and Where filter.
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
	skippedCount := 0
	for _, n := range view.Nodes {
		if n.Phase > maxPhase {
			maxPhase = n.Phase
		}
		switch n.Status {
		case "succeeded":
			succeededCount++
		case "failed":
			failedCount++
		case "skipped":
			skippedCount++
		}
	}

	overall := "succeeded"
	label := "Resolvers Complete"
	if failedCount > 0 {
		overall = "failed"
		label = "Resolvers Failed"
	}

	banner := FormatCompletionBanner(overall, elapsed, succeededCount, failedCount, skippedCount)
	if opts.Title != "" {
		view.Title = fmt.Sprintf("%s (%s · %s)", opts.Title, overall, elapsed)
	}
	view.Banner = banner
	if view.Summary == nil {
		view.Summary = make(map[string]any)
	}
	view.Summary["status"] = overall
	view.Summary["duration"] = elapsed
	view.Summary["banner"] = banner

	var countPart string
	if failedCount > 0 {
		countPart = fmt.Sprintf("%d failed", failedCount)
	} else if totalNodes > 0 {
		countPart = fmt.Sprintf("%d/%d succeeded", succeededCount, totalNodes)
	}
	view.Nodes = append(view.Nodes, Node{
		ID:        uniqueNodeID(view.Nodes, "__summary"),
		Label:     label,
		Kind:      "summary",
		Phase:     maxPhase + 1,
		Status:    overall,
		RunStatus: banner,
		Duration:  elapsed,
		Subtitle:  joinSubtitleParts(elapsed, countPart),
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
