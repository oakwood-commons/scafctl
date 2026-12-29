// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package output

import (
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	"golang.org/x/term"
)

// ProgressMode controls how execution progress is rendered on stderr.
type ProgressMode string

const (
	// ProgressModeAuto selects TTY rendering on interactive terminals and plain
	// sequential output on pipes, redirected streams, dumb terminals, or CI.
	ProgressModeAuto ProgressMode = "auto"

	// ProgressModeTTY renders commit-above scrollback lines with a single pinned
	// bottom spinner line for active work.
	ProgressModeTTY ProgressMode = "tty"

	// ProgressModePlain renders sequential newline-terminated lines without ANSI
	// cursor escapes or spinner animations.
	ProgressModePlain ProgressMode = "plain"

	// ProgressModeNone suppresses progress rendering and spinner animations.
	ProgressModeNone ProgressMode = "none"
)

// Progress timing and layout defaults.
const (
	// DefaultSpinnerInterval is the frame refresh cadence for the pinned TTY spinner.
	DefaultSpinnerInterval = 80 * time.Millisecond

	// DefaultAntiFlickerDelay delays the initial pinned spinner paint so fast
	// executions complete cleanly without flashing a transient spinner line.
	DefaultAntiFlickerDelay = 85 * time.Millisecond

	// DefaultStreamLullDuration is the quiet window after streamed stdout/stderr
	// writes before the pinned bottom spinner reappears automatically.
	DefaultStreamLullDuration = 250 * time.Millisecond

	// DefaultTerminalWidth is used when stderr width cannot be queried from the OS.
	DefaultTerminalWidth = 80

	// DefaultProgressLabel is the fallback activity label shown on the spinner line.
	DefaultProgressLabel = "Running"
)

const (
	skipReasonCondition        = "condition"
	skipReasonDependencyFailed = "dependency-failed"
	skipReasonUpToDate         = "up-to-date"

	ansiClearLine = "\r\x1b[K"
)

var (
	unicodeSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	asciiSpinnerFrames   = []string{"|", "/", "-", "\\"}

	progressSuccessStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#00FF00")).Bold(true)
	progressErrorStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#FF0000")).Bold(true)
	progressErrorText    = lipgloss.NewStyle().Foreground(lipgloss.Color("#FF0000"))
	progressWarnStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFF00"))
	progressMutedStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#808080"))
	progressSpinnerStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#00FFFF"))
)

// ValidProgressModes returns the canonical --progress mode values.
func ValidProgressModes() []string {
	return []string{
		string(ProgressModeAuto),
		string(ProgressModeTTY),
		string(ProgressModePlain),
		string(ProgressModeNone),
	}
}

// ParseProgressMode validates and normalizes a --progress flag value.
// An empty string resolves to ProgressModeAuto. Boolean values "true" and
// "false" are accepted as backward-compatible aliases for "tty" and "none".
func ParseProgressMode(raw string) (ProgressMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(ProgressModeAuto):
		return ProgressModeAuto, nil
	case string(ProgressModeTTY), "true":
		return ProgressModeTTY, nil
	case string(ProgressModePlain):
		return ProgressModePlain, nil
	case string(ProgressModeNone), "false":
		return ProgressModeNone, nil
	default:
		return "", fmt.Errorf("invalid progress mode %q (valid: auto, tty, plain, none)", raw)
	}
}

// ProgressResolveOptions captures the execution environment inputs used to
// resolve an effective ProgressMode from a raw --progress flag value.
type ProgressResolveOptions struct {
	IsTTY bool
	IsCI  bool
	Quiet bool
	// Interactive suppresses inline stderr progress when an interactive
	// full-screen TUI owns the terminal concurrently with execution (such as
	// live-streaming -o graph -i). Commands that open an interactive viewer
	// only after execution completes should leave this false so inline
	// progress renders while work runs.
	Interactive         bool
	StructuredOutput    bool
	Verbose             bool
	SilentWhenAutoPlain bool
}

// ResolveProgressMode determines the effective ProgressMode for a command run.
// Quiet (-q), concurrent interactive TUI sessions (opts.Interactive), and
// structured (-o) invocations suppress TTY spinners; verbose runs switch to
// sequential plain transcripts.
func ResolveProgressMode(raw string, opts ProgressResolveOptions) (ProgressMode, error) {
	mode, err := ParseProgressMode(raw)
	if err != nil {
		return "", err
	}
	if mode == ProgressModeNone || opts.Quiet || opts.Interactive {
		return ProgressModeNone, nil
	}
	if opts.Verbose {
		return ProgressModePlain, nil
	}
	if opts.StructuredOutput {
		return ProgressModeNone, nil
	}
	switch mode {
	case ProgressModeNone:
		return ProgressModeNone, nil
	case ProgressModeTTY:
		return ProgressModeTTY, nil
	case ProgressModePlain:
		return ProgressModePlain, nil
	case ProgressModeAuto:
		if !opts.IsTTY || opts.IsCI {
			if opts.SilentWhenAutoPlain {
				return ProgressModeNone, nil
			}
			return ProgressModePlain, nil
		}
		return ProgressModeTTY, nil
	default:
		return ProgressModePlain, nil
	}
}

// IsTerminalWriter reports whether w is an interactive terminal capable of
// inline cursor control (not nil, not a pipe/buffer, not os.DevNull, and TERM != "dumb").
func IsTerminalWriter(w io.Writer) bool {
	if w == nil || os.Getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fd := f.Fd()
	if fd > uintptr(math.MaxInt) {
		return false
	}
	return term.IsTerminal(int(fd))
}

func queryTerminalWidth(w io.Writer) int {
	f, ok := w.(*os.File)
	if !ok {
		return DefaultTerminalWidth
	}
	fd := f.Fd()
	if fd > uintptr(math.MaxInt) {
		return DefaultTerminalWidth
	}
	width, _, err := term.GetSize(int(fd))
	if err != nil || width <= 0 {
		return DefaultTerminalWidth
	}
	return width
}

// ProgressEventKind identifies a lifecycle event consumed by LiveRenderer or
// external progress listeners (such as an interactive TUI).
type ProgressEventKind string

const (
	ProgressEventPhaseStart      ProgressEventKind = "phase_start"
	ProgressEventPhaseComplete   ProgressEventKind = "phase_complete"
	ProgressEventItemStart       ProgressEventKind = "item_start"
	ProgressEventItemComplete    ProgressEventKind = "item_complete"
	ProgressEventItemFailed      ProgressEventKind = "item_failed"
	ProgressEventItemSkipped     ProgressEventKind = "item_skipped"
	ProgressEventItemTimeout     ProgressEventKind = "item_timeout"
	ProgressEventItemCancelled   ProgressEventKind = "item_cancelled"
	ProgressEventItemRetry       ProgressEventKind = "item_retry"
	ProgressEventForEachUpdate   ProgressEventKind = "foreach_update"
	ProgressEventFinallyStart    ProgressEventKind = "finally_start"
	ProgressEventFinallyComplete ProgressEventKind = "finally_complete"
)

// ProgressEvent is a decoupled, immutable execution lifecycle event.
type ProgressEvent struct {
	Kind        ProgressEventKind
	Timestamp   time.Time
	Phase       int
	ItemNames   []string
	Name        string
	Description string
	Elapsed     time.Duration
	Err         error
	ErrText     string
	Hints       []string
	Reason      string
	Attempt     int
	MaxAttempts int
	Completed   int
	Total       int
	Timeout     time.Duration
}

// ProgressListener receives normalized ProgressEvent notifications outside the
// renderer lock so interactive UIs or telemetry hooks can consume the same
// lifecycle stream without coupling to ANSI terminal output.
type ProgressListener interface {
	OnProgressEvent(event ProgressEvent)
}

// ProgressListenerFunc adapts a function to ProgressListener.
type ProgressListenerFunc func(event ProgressEvent)

// OnProgressEvent invokes f when non-nil.
func (f ProgressListenerFunc) OnProgressEvent(event ProgressEvent) {
	if f != nil {
		f(event)
	}
}

// ActiveProgressItem describes an item currently executing.
type ActiveProgressItem struct {
	Name             string
	Description      string
	StartedAt        time.Time
	ForEachCompleted int
	ForEachTotal     int
	RetryAttempt     int
	RetryMax         int
}

// ProgressSnapshot is a thread-safe, read-only view of execution progress state.
type ProgressSnapshot struct {
	Mode             ProgressMode
	CurrentPhase     int
	InFinally        bool
	Total            int
	Succeeded        int
	Failed           int
	Skipped          int
	ConditionSkipped int
	DepFailedSkipped int
	Cancelled        int
	Active           []ActiveProgressItem
	Elapsed          time.Duration
}

type forEachGroup struct {
	base             string
	total            int
	succeeded        int
	failed           int
	skippedCondition int
	skippedDepFailed int
	skippedOther     int
	lastSkipReason   string
	cancelled        int
	startedAt        time.Time
	lastCompletedAt  time.Time
	flushed          bool
}

func (g *forEachGroup) doneCount() int {
	return g.succeeded + g.failed + g.skippedCondition + g.skippedDepFailed + g.skippedOther + g.cancelled
}

// LiveRendererOption configures a LiveRenderer instance.
type LiveRendererOption func(*LiveRenderer)

// WithProgressMode sets the effective ProgressMode for rendering.
func WithProgressMode(mode ProgressMode) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.mode = mode
	}
}

// WithCIDialect configures the CI workflow command dialect (e.g. GitHub Actions).
func WithCIDialect(dialect CIDialect) LiveRendererOption {
	return func(r *LiveRenderer) {
		if dialect != nil {
			r.dialect = dialect
		}
	}
}

// WithNoColor disables ANSI color styling and replaces Unicode status glyphs
// and spinner frames with pure ASCII equivalents.
func WithNoColor(noColor bool) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.noColor = noColor
	}
}

// WithVerbose enables full sequential transcript output (==>, done:, skipped:,
// retry, and forEach iteration lines).
func WithVerbose(verbose bool) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.verbose = verbose
	}
}

// WithQuiet suppresses non-error progress and CI group output.
func WithQuiet(quiet bool) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.quiet = quiet
	}
}

// WithTotal sets the expected total number of execution items, when known.
func WithTotal(total int) LiveRendererOption {
	return func(r *LiveRenderer) {
		if total >= 0 {
			r.total = total
		}
	}
}

// WithLabel sets the activity verb displayed on the pinned spinner line.
func WithLabel(label string) LiveRendererOption {
	return func(r *LiveRenderer) {
		if strings.TrimSpace(label) != "" {
			r.label = label
		}
	}
}

// WithCommitCompleted controls whether non-verbose completed and failed items
// commit a scrollback line above the pinned spinner in TTY mode. Setting false
// produces a transient spinner that erases cleanly on completion so callers can
// emit their own summary afterward, while plain and verbose modes still print
// per-item lines.
func WithCommitCompleted(commit bool) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.commitCompleted = commit
	}
}

// WithShowConditionSkips controls whether condition-based item skips
// (Reason: "condition") emit a scrollback line in non-verbose plain progress
// mode. By default they stay hidden unless --verbose is enabled.
func WithShowConditionSkips(show bool) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.showConditionSkips = show
	}
}

// WithItemNoun overrides the singular and plural nouns used in summary notices
// such as collapsed dependency-failed skip messages (defaults to "action" / "actions").
func WithItemNoun(singular, plural string) LiveRendererOption {
	return func(r *LiveRenderer) {
		if s := strings.TrimSpace(singular); s != "" {
			r.itemSingular = s
		}
		if p := strings.TrimSpace(plural); p != "" {
			r.itemPlural = p
		}
	}
}

// WithAntiFlickerDelay overrides the delay before the first TTY spinner paint.
func WithAntiFlickerDelay(d time.Duration) LiveRendererOption {
	return func(r *LiveRenderer) {
		if d >= 0 {
			r.antiFlickerDelay = d
		}
	}
}

// WithSpinnerInterval overrides the TTY spinner animation refresh interval.
func WithSpinnerInterval(d time.Duration) LiveRendererOption {
	return func(r *LiveRenderer) {
		if d > 0 {
			r.spinnerInterval = d
		}
	}
}

// WithStreamLullDuration overrides the quiet window after streamed output
// before the paused TTY spinner reappears automatically.
func WithStreamLullDuration(d time.Duration) LiveRendererOption {
	return func(r *LiveRenderer) {
		if d > 0 {
			r.streamLullDuration = d
		}
	}
}

// WithTerminalWidth overrides terminal width detection for line truncation.
func WithTerminalWidth(width int) LiveRendererOption {
	return func(r *LiveRenderer) {
		if width > 0 {
			r.fixedWidth = width
		}
	}
}

// WithProgressListener registers an external listener notified of every event.
func WithProgressListener(listener ProgressListener) LiveRendererOption {
	return func(r *LiveRenderer) {
		r.listener = listener
	}
}

// LiveRenderer renders unified execution progress for actions, resolvers, and
// functional tests. In TTY mode it commits completed lines into scrollback and
// maintains a single pinned bottom spinner line synchronized with streamed
// stdout/stderr writes via WrapWriter.
type LiveRenderer struct {
	out                io.Writer
	mode               ProgressMode
	dialect            CIDialect
	noColor            bool
	verbose            bool
	quiet              bool
	total              int
	label              string
	itemSingular       string
	itemPlural         string
	commitCompleted    bool
	showConditionSkips bool
	antiFlickerDelay   time.Duration
	spinnerInterval    time.Duration
	streamLullDuration time.Duration
	fixedWidth         int
	listener           ProgressListener

	mu                sync.Mutex
	startedAt         time.Time
	started           bool
	stopped           bool
	stopCh            chan struct{}
	wg                sync.WaitGroup
	spinnerArmed      bool
	spinnerVisible    bool
	frameIdx          int
	errAtLineStart    *bool
	screenAtLineStart bool
	targetLineStarts  map[io.Writer]*bool
	streamPaused      bool
	lullTimer         *time.Timer
	lullSeq           uint64
	activeGroup       string
	printedFailure    bool
	currentPhase      int
	inFinally         bool
	active            map[string]*ActiveProgressItem
	activeOrder       []string
	succeeded         int
	failed            int
	skipped           int
	conditionSkipped  int
	depFailedSkipped  []string
	cancelled         int
	rootDone          int
	forEachGroups     map[string]*forEachGroup
	forEachOrder      []string
}

// NewLiveRenderer constructs a LiveRenderer targeting out (typically stderr).
func NewLiveRenderer(out io.Writer, opts ...LiveRendererOption) *LiveRenderer {
	errLineStart := true
	r := &LiveRenderer{
		out:                out,
		mode:               ProgressModePlain,
		dialect:            PlainCIDialect(),
		label:              DefaultProgressLabel,
		commitCompleted:    true,
		antiFlickerDelay:   DefaultAntiFlickerDelay,
		spinnerInterval:    DefaultSpinnerInterval,
		streamLullDuration: DefaultStreamLullDuration,
		startedAt:          time.Now(),
		errAtLineStart:     &errLineStart,
		screenAtLineStart:  true,
		targetLineStarts:   make(map[io.Writer]*bool),
		active:             make(map[string]*ActiveProgressItem),
		forEachGroups:      make(map[string]*forEachGroup),
	}
	if unwrapped := unwrapStreamInterceptor(out); unwrapped != nil && isComparableWriter(unwrapped) {
		r.targetLineStarts[unwrapped] = r.errAtLineStart
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	if r.dialect == nil {
		r.dialect = PlainCIDialect()
	}
	return r
}

// Mode returns the effective ProgressMode of this renderer.
func (r *LiveRenderer) Mode() ProgressMode {
	return r.mode
}

// Start begins the background anti-flicker and spinner ticker in TTY mode.
// Calling Start multiple times or after Stop is a safe no-op.
func (r *LiveRenderer) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.startLocked()
}

func (r *LiveRenderer) startLocked() {
	if r.started || r.stopped {
		return
	}
	r.started = true
	r.startedAt = time.Now()
	if r.mode != ProgressModeTTY || r.out == nil || r.quiet {
		return
	}
	r.stopCh = make(chan struct{})
	r.wg.Add(1)
	go r.tickerLoop(r.stopCh)
}

func (r *LiveRenderer) tickerLoop(stopCh <-chan struct{}) {
	defer r.wg.Done()

	if r.antiFlickerDelay > 0 {
		delayTimer := time.NewTimer(r.antiFlickerDelay)
		select {
		case <-stopCh:
			if !delayTimer.Stop() {
				select {
				case <-delayTimer.C:
				default:
				}
			}
			return
		case <-delayTimer.C:
		}
	}

	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	r.spinnerArmed = true
	if !r.streamPaused && r.hasActiveLocked() {
		r.drawSpinnerLocked()
	}
	r.mu.Unlock()

	ticker := time.NewTicker(r.spinnerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			r.mu.Lock()
			if r.stopped {
				r.mu.Unlock()
				return
			}
			r.frameIdx++
			if r.spinnerArmed && !r.streamPaused && r.hasActiveLocked() {
				r.drawSpinnerLocked()
			}
			r.mu.Unlock()
		}
	}
}

// Stop halts the background spinner goroutine, erases any pinned bottom spinner
// line, flushes pending collapsed forEach and dependency-failed skip summaries,
// and closes any open CI log group. Stop is idempotent and must be called before
// writing final workflow outputs or structured command output.
func (r *LiveRenderer) Stop() time.Duration {
	r.mu.Lock()
	if r.stopped {
		elapsed := time.Since(r.startedAt)
		r.mu.Unlock()
		return elapsed
	}
	r.stopped = true
	stopCh := r.stopCh
	if r.lullTimer != nil {
		r.lullTimer.Stop()
		r.lullTimer = nil
	}
	r.lullSeq++
	r.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
		r.wg.Wait()
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	r.clearSpinnerLocked()
	r.flushAllForEachGroupsLocked()
	r.emitCollapsedDepFailedLocked()
	r.forceCloseGroupLocked()
	if r.out != nil && (!*r.errAtLineStart || (r.mode == ProgressModeTTY && !r.screenAtLineStart)) {
		_, _ = r.out.Write([]byte{'\n'})
		*r.errAtLineStart = true
		r.screenAtLineStart = true
	}
	return time.Since(r.startedAt)
}

// TotalDuration returns the elapsed time since the renderer started.
func (r *LiveRenderer) TotalDuration() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.startedAt)
}

// PrintedFailure reports whether this renderer emitted at least one failure or
// timeout diagnostic line.
func (r *LiveRenderer) PrintedFailure() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.printedFailure
}

// Snapshot returns a thread-safe copy of the current progress state.
func (r *LiveRenderer) Snapshot() ProgressSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()

	active := make([]ActiveProgressItem, 0, len(r.activeOrder))
	for _, name := range r.activeOrder {
		if item, ok := r.active[name]; ok {
			active = append(active, *item)
		}
	}
	return ProgressSnapshot{
		Mode:             r.mode,
		CurrentPhase:     r.currentPhase,
		InFinally:        r.inFinally,
		Total:            r.total,
		Succeeded:        r.succeeded,
		Failed:           r.failed,
		Skipped:          r.skipped,
		ConditionSkipped: r.conditionSkipped,
		DepFailedSkipped: len(r.depFailedSkipped),
		Cancelled:        r.cancelled,
		Active:           active,
		Elapsed:          time.Since(r.startedAt),
	}
}

// Emit ingests a ProgressEvent, updates internal state, renders any terminal
// output required by the current mode, and notifies any registered listener.
func (r *LiveRenderer) Emit(ev ProgressEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}

	r.mu.Lock()
	if !r.started && !r.stopped && (ev.Kind == ProgressEventPhaseStart || ev.Kind == ProgressEventItemStart) {
		r.startLocked()
	}
	switch ev.Kind {
	case ProgressEventPhaseStart:
		r.handlePhaseStartLocked(ev)
	case ProgressEventPhaseComplete:
		r.handlePhaseCompleteLocked(ev)
	case ProgressEventFinallyStart:
		r.inFinally = true
	case ProgressEventFinallyComplete:
		r.inFinally = false
		r.flushAllForEachGroupsLocked()
	case ProgressEventItemStart:
		r.handleItemStartLocked(ev)
	case ProgressEventItemComplete:
		r.handleItemCompleteLocked(ev)
	case ProgressEventItemFailed:
		r.handleItemFailedLocked(ev)
	case ProgressEventItemSkipped:
		r.handleItemSkippedLocked(ev)
	case ProgressEventItemTimeout:
		r.handleItemTimeoutLocked(ev)
	case ProgressEventItemCancelled:
		r.handleItemCancelledLocked(ev)
	case ProgressEventItemRetry:
		r.handleItemRetryLocked(ev)
	case ProgressEventForEachUpdate:
		r.handleForEachUpdateLocked(ev)
	}
	listener := r.listener
	r.mu.Unlock()

	if listener != nil {
		listener.OnProgressEvent(ev)
	}
}

func (r *LiveRenderer) handlePhaseStartLocked(ev ProgressEvent) {
	r.currentPhase = ev.Phase
	if r.verbose {
		return
	}
	counts := make(map[string]int)
	var bases []string
	for _, name := range ev.ItemNames {
		if base, ok := parseForEachName(name); ok {
			if counts[base] == 0 {
				bases = append(bases, base)
			}
			counts[base]++
		}
	}
	for _, base := range bases {
		g, exists := r.forEachGroups[base]
		if !exists {
			g = &forEachGroup{base: base, startedAt: ev.Timestamp}
			r.forEachGroups[base] = g
			r.forEachOrder = append(r.forEachOrder, base)
		}
		g.total += counts[base]
	}
}

func (r *LiveRenderer) handlePhaseCompleteLocked(_ ProgressEvent) {
	r.flushAllForEachGroupsLocked()
}

func (r *LiveRenderer) handleItemStartLocked(ev ProgressEvent) {
	if _, exists := r.active[ev.Name]; !exists {
		r.activeOrder = append(r.activeOrder, ev.Name)
	}
	r.active[ev.Name] = &ActiveProgressItem{
		Name:        ev.Name,
		Description: ev.Description,
		StartedAt:   ev.Timestamp,
	}

	if !r.verbose {
		if base, ok := parseForEachName(ev.Name); ok {
			g := r.ensureForEachGroupLocked(base, ev.Timestamp)
			if g.startedAt.IsZero() {
				g.startedAt = ev.Timestamp
			}
		}
	}

	if !r.quiet && r.activeGroup == "" {
		if grp := r.dialect.GroupStart(ev.Name, ev.Description); grp != "" {
			r.writeDirectiveLocked(grp)
			r.activeGroup = ev.Name
		}
	}

	if r.verbose && r.shouldEmitProgressLocked() {
		safeName := r.dialect.SanitizeInline(ev.Name)
		safeDesc := r.dialect.SanitizeInline(ev.Description)
		if safeDesc != "" {
			r.commitLineLocked(fmt.Sprintf("==> %s: %s", safeName, safeDesc))
		} else {
			r.commitLineLocked(fmt.Sprintf("==> %s", safeName))
		}
		return
	}

	if r.mode == ProgressModeTTY && r.spinnerArmed && !r.streamPaused && !r.stopped {
		r.drawSpinnerLocked()
	}
}

func (r *LiveRenderer) handleItemCompleteLocked(ev ProgressEvent) {
	elapsed := r.resolveElapsedLocked(ev.Name, ev.Elapsed, ev.Timestamp)
	r.removeActiveLocked(ev.Name)
	r.succeeded++
	if !isNestedItem(ev.Name) {
		r.rootDone++
	}

	if r.verbose {
		if r.shouldEmitProgressLocked() {
			r.commitLineLocked(fmt.Sprintf("    done: %s (%s)", r.dialect.SanitizeInline(ev.Name), formatProgressElapsed(elapsed)))
		}
		r.closeGroupLocked(ev.Name)
		return
	}

	if base, ok := parseForEachName(ev.Name); ok {
		g := r.ensureForEachGroupLocked(base, ev.Timestamp)
		g.succeeded++
		g.lastCompletedAt = ev.Timestamp
		r.closeGroupLocked(ev.Name)
		if g.total > 0 && g.doneCount() >= g.total {
			r.flushForEachGroupLocked(g)
		} else if r.mode == ProgressModeTTY && r.spinnerArmed && !r.streamPaused && !r.stopped {
			if r.hasActiveLocked() {
				r.drawSpinnerLocked()
			} else {
				r.clearSpinnerLocked()
			}
		}
		return
	}

	if r.shouldEmitCompletedLineLocked() {
		safeName := r.dialect.SanitizeInline(ev.Name)
		r.commitLineLocked(r.formatSuccessLine(fmt.Sprintf("%s (%s)", safeName, formatProgressElapsed(elapsed))))
	} else if r.mode == ProgressModeTTY && r.spinnerVisible && !r.hasActiveLocked() {
		r.clearSpinnerLocked()
	}
	r.closeGroupLocked(ev.Name)
}

func (r *LiveRenderer) handleItemFailedLocked(ev ProgressEvent) {
	elapsed := r.resolveElapsedLocked(ev.Name, ev.Elapsed, ev.Timestamp)
	r.removeActiveLocked(ev.Name)
	r.failed++
	if !isNestedItem(ev.Name) {
		r.rootDone++
	}

	emitFailureLine := r.commitCompleted || r.mode == ProgressModePlain || r.verbose
	if emitFailureLine {
		r.printedFailure = true
	}

	var group *forEachGroup
	if !r.verbose {
		if base, ok := parseForEachName(ev.Name); ok {
			group = r.ensureForEachGroupLocked(base, ev.Timestamp)
			group.failed++
			group.lastCompletedAt = ev.Timestamp
		}
	}

	safeName := r.dialect.SanitizeInline(ev.Name)
	errText := ev.ErrText
	if errText == "" && ev.Err != nil {
		errText = ev.Err.Error()
	}

	if r.out != nil && emitFailureLine {
		var body string
		if errText != "" {
			body = fmt.Sprintf("%s (%s): %s", safeName, formatProgressElapsed(elapsed), r.dialect.SanitizeMultiline(errText))
		} else {
			body = fmt.Sprintf("%s (%s)", safeName, formatProgressElapsed(elapsed))
		}
		r.commitLineLocked(r.formatErrorLine(body))
		if !r.quiet {
			for _, hint := range ev.Hints {
				if trimmed := strings.TrimSpace(hint); trimmed != "" {
					r.commitLineLocked(r.formatHintLine(r.dialect.SanitizeMultiline(trimmed)))
				}
			}
		}
	} else {
		r.refreshOrClearSpinnerLocked()
	}

	r.forceCloseGroupLocked()
	if errText != "" {
		if ann := r.dialect.ErrorAnnotation(ev.Name, errText); ann != "" {
			r.writeDirectiveLocked(ann)
		}
	}

	if group != nil && group.total > 0 && group.doneCount() >= group.total {
		r.flushForEachGroupLocked(group)
	}
}

func (r *LiveRenderer) handleItemSkippedLocked(ev ProgressEvent) {
	r.removeActiveLocked(ev.Name)
	r.skipped++
	if !isNestedItem(ev.Name) {
		r.rootDone++
	}

	reason := strings.TrimSpace(ev.Reason)
	if reason == skipReasonCondition {
		r.conditionSkipped++
	}

	if r.verbose {
		if r.shouldEmitProgressLocked() {
			r.commitLineLocked(fmt.Sprintf("    skipped: %s (%s)", r.dialect.SanitizeInline(ev.Name), r.dialect.SanitizeInline(reason)))
		}
		return
	}

	var group *forEachGroup
	if base, ok := parseForEachName(ev.Name); ok {
		group = r.ensureForEachGroupLocked(base, ev.Timestamp)
		switch reason {
		case skipReasonCondition:
			group.skippedCondition++
		case skipReasonDependencyFailed:
			group.skippedDepFailed++
		default:
			group.skippedOther++
			if reason != "" {
				group.lastSkipReason = reason
			}
		}
	}

	emitted := false
	switch reason {
	case skipReasonCondition:
		// Condition-based skips stay hidden by default unless opted into or --verbose is enabled.
		if group == nil && r.showConditionSkips && r.shouldEmitCompletedLineLocked() {
			safeName := r.dialect.SanitizeInline(ev.Name)
			r.commitLineLocked(r.formatSkipLine(fmt.Sprintf("%s (condition false)", safeName)))
			emitted = true
		}
	case skipReasonDependencyFailed:
		r.depFailedSkipped = append(r.depFailedSkipped, ev.Name)
	default:
		if group == nil && r.shouldEmitCompletedLineLocked() {
			safeName := r.dialect.SanitizeInline(ev.Name)
			if reason != "" {
				r.commitLineLocked(r.formatSkipLine(fmt.Sprintf("%s (%s)", safeName, r.dialect.SanitizeInline(reason))))
			} else {
				r.commitLineLocked(r.formatSkipLine(safeName))
			}
			emitted = true
		}
	}

	if group != nil && group.total > 0 && group.doneCount() >= group.total {
		r.flushForEachGroupLocked(group)
	} else if !emitted {
		r.refreshOrClearSpinnerLocked()
	}
}

func (r *LiveRenderer) handleItemTimeoutLocked(ev ProgressEvent) {
	elapsed := r.resolveElapsedLocked(ev.Name, ev.Elapsed, ev.Timestamp)
	r.removeActiveLocked(ev.Name)
	r.failed++
	if !isNestedItem(ev.Name) {
		r.rootDone++
	}

	emitFailureLine := r.commitCompleted || r.mode == ProgressModePlain || r.verbose
	if emitFailureLine {
		r.printedFailure = true
	}

	var group *forEachGroup
	if !r.verbose {
		if base, ok := parseForEachName(ev.Name); ok {
			group = r.ensureForEachGroupLocked(base, ev.Timestamp)
			group.failed++
			group.lastCompletedAt = ev.Timestamp
		}
	}

	safeName := r.dialect.SanitizeInline(ev.Name)
	if r.out != nil && emitFailureLine {
		r.commitLineLocked(r.formatErrorLine(fmt.Sprintf("timeout: %s (after %s)", safeName, formatProgressElapsed(elapsed))))
	} else {
		r.refreshOrClearSpinnerLocked()
	}
	r.forceCloseGroupLocked()

	msg := fmt.Sprintf("action timed out after %s", formatProgressElapsed(elapsed))
	if ev.Timeout > 0 {
		msg = fmt.Sprintf("action timed out after %v", ev.Timeout)
	}
	if ann := r.dialect.ErrorAnnotation(ev.Name, msg); ann != "" {
		r.writeDirectiveLocked(ann)
	}

	if group != nil && group.total > 0 && group.doneCount() >= group.total {
		r.flushForEachGroupLocked(group)
	}
}

func (r *LiveRenderer) refreshOrClearSpinnerLocked() {
	if r.mode != ProgressModeTTY || !r.spinnerVisible {
		return
	}
	if r.hasActiveLocked() && !r.streamPaused && !r.stopped && r.spinnerArmed {
		r.drawSpinnerLocked()
	} else {
		r.clearSpinnerLocked()
	}
}

func (r *LiveRenderer) handleItemCancelledLocked(ev ProgressEvent) {
	elapsed := r.resolveElapsedLocked(ev.Name, ev.Elapsed, ev.Timestamp)
	r.removeActiveLocked(ev.Name)
	r.cancelled++
	if !isNestedItem(ev.Name) {
		r.rootDone++
	}

	if r.verbose {
		if r.shouldEmitProgressLocked() {
			r.commitLineLocked(fmt.Sprintf("    cancelled: %s (%s)", r.dialect.SanitizeInline(ev.Name), formatProgressElapsed(elapsed)))
		}
		r.closeGroupLocked(ev.Name)
		return
	}

	if base, ok := parseForEachName(ev.Name); ok {
		g := r.ensureForEachGroupLocked(base, ev.Timestamp)
		g.cancelled++
		g.lastCompletedAt = ev.Timestamp
		r.closeGroupLocked(ev.Name)
		if g.total > 0 && g.doneCount() >= g.total {
			r.flushForEachGroupLocked(g)
		}
		return
	}

	if r.shouldEmitCompletedLineLocked() {
		r.commitLineLocked(r.formatCancelLine(fmt.Sprintf("%s (cancelled, %s)", r.dialect.SanitizeInline(ev.Name), formatProgressElapsed(elapsed))))
	}
	r.closeGroupLocked(ev.Name)
}

func (r *LiveRenderer) handleItemRetryLocked(ev ProgressEvent) {
	if item, ok := r.active[ev.Name]; ok {
		item.RetryAttempt = ev.Attempt
		item.RetryMax = ev.MaxAttempts
	}

	errText := ev.ErrText
	if errText == "" && ev.Err != nil {
		errText = ev.Err.Error()
	}
	safeName := r.dialect.SanitizeInline(ev.Name)
	safeErr := r.dialect.SanitizeMultiline(errText)

	if r.verbose {
		if r.shouldEmitProgressLocked() {
			r.commitLineLocked(fmt.Sprintf("    retry %d/%d: %s: %s", ev.Attempt, ev.MaxAttempts, safeName, safeErr))
		}
		return
	}

	if r.shouldEmitProgressLocked() {
		r.commitLineLocked(r.formatWarnLine(fmt.Sprintf("retry %d/%d: %s: %s", ev.Attempt, ev.MaxAttempts, safeName, safeErr)))
	}
}

func (r *LiveRenderer) handleForEachUpdateLocked(ev ProgressEvent) {
	if item, ok := r.active[ev.Name]; ok {
		item.ForEachCompleted = ev.Completed
		item.ForEachTotal = ev.Total
	}
	if r.verbose && r.shouldEmitProgressLocked() {
		r.commitLineLocked(fmt.Sprintf("[ACTION] %s: %d/%d iterations complete", r.dialect.SanitizeInline(ev.Name), ev.Completed, ev.Total))
		return
	}
	if !r.verbose && ev.Total > 0 {
		g := r.ensureForEachGroupLocked(ev.Name, ev.Timestamp)
		if ev.Total > g.total {
			g.total = ev.Total
		}
		if g.doneCount() >= g.total {
			r.flushForEachGroupLocked(g)
		}
	}
	if r.mode == ProgressModeTTY && r.spinnerArmed && !r.streamPaused && !r.stopped && r.hasActiveLocked() {
		r.drawSpinnerLocked()
	}
}

func (r *LiveRenderer) ensureForEachGroupLocked(base string, now time.Time) *forEachGroup {
	g, ok := r.forEachGroups[base]
	if !ok || g.flushed {
		g = &forEachGroup{base: base, startedAt: now}
		r.forEachGroups[base] = g
		if !ok {
			r.forEachOrder = append(r.forEachOrder, base)
		}
	}
	return g
}

func (r *LiveRenderer) flushAllForEachGroupsLocked() {
	for _, base := range r.forEachOrder {
		if g, ok := r.forEachGroups[base]; ok && !g.flushed {
			r.flushForEachGroupLocked(g)
		}
	}
}

func (r *LiveRenderer) flushForEachGroupLocked(g *forEachGroup) {
	if g == nil || g.flushed {
		return
	}
	g.flushed = true
	if r.verbose || !r.shouldEmitCompletedLineLocked() {
		return
	}
	total := g.total
	if total == 0 {
		total = g.doneCount()
	}
	if total == 0 {
		return
	}
	elapsed := g.lastCompletedAt.Sub(g.startedAt)
	if elapsed < 0 {
		elapsed = 0
	}
	safeBase := r.dialect.SanitizeInline(g.base)

	switch {
	case g.succeeded > 0 && g.failed == 0 && g.cancelled == 0:
		r.commitLineLocked(r.formatSuccessLine(fmt.Sprintf("%s (%d/%d, %s)", safeBase, g.succeeded, total, formatProgressElapsed(elapsed))))
	case g.failed == 0 && g.cancelled > 0 && g.succeeded == 0:
		r.commitLineLocked(r.formatCancelLine(fmt.Sprintf("%s (%d/%d cancelled, %s)", safeBase, g.cancelled, total, formatProgressElapsed(elapsed))))
	case g.failed == 0 && g.cancelled > 0:
		r.commitLineLocked(r.formatCancelLine(fmt.Sprintf("%s (%d/%d succeeded, %d cancelled, %s)", safeBase, g.succeeded, total, g.cancelled, formatProgressElapsed(elapsed))))
	case g.failed > 0 && g.succeeded > 0 && g.cancelled > 0:
		r.commitLineLocked(r.formatErrorLine(fmt.Sprintf("%s (%d/%d succeeded, %d failed, %d cancelled, %s)", safeBase, g.succeeded, total, g.failed, g.cancelled, formatProgressElapsed(elapsed))))
	case g.failed > 0 && g.succeeded > 0:
		r.commitLineLocked(r.formatErrorLine(fmt.Sprintf("%s (%d/%d succeeded, %d failed, %s)", safeBase, g.succeeded, total, g.failed, formatProgressElapsed(elapsed))))
	case g.succeeded == 0 && g.failed == 0 && g.cancelled == 0 && g.skippedOther > 0:
		reason := g.lastSkipReason
		if reason == "" {
			reason = "skipped"
		}
		r.commitLineLocked(r.formatSkipLine(fmt.Sprintf("%s (%d/%d %s)", safeBase, g.skippedOther, total, r.dialect.SanitizeInline(reason))))
	}
}

func (r *LiveRenderer) emitCollapsedDepFailedLocked() {
	if r.verbose || len(r.depFailedSkipped) == 0 || !r.shouldEmitProgressLocked() {
		return
	}
	noun := r.itemPlural
	if noun == "" {
		noun = "actions"
	}
	if len(r.depFailedSkipped) == 1 {
		noun = r.itemSingular
		if noun == "" {
			noun = "action"
		}
	}
	msg := fmt.Sprintf("%d downstream %s skipped (use --verbose for full list)", len(r.depFailedSkipped), noun)
	r.commitLineLocked(r.formatSkipLine(msg))
}

func (r *LiveRenderer) shouldEmitProgressLocked() bool {
	return r.out != nil && !r.quiet && r.mode != ProgressModeNone
}

func (r *LiveRenderer) shouldEmitCompletedLineLocked() bool {
	if !r.shouldEmitProgressLocked() {
		return false
	}
	if r.mode == ProgressModePlain {
		return true
	}
	return r.commitCompleted
}

func (r *LiveRenderer) resolveElapsedLocked(name string, provided time.Duration, now time.Time) time.Duration {
	if provided > 0 {
		return provided
	}
	if item, ok := r.active[name]; ok && !item.StartedAt.IsZero() {
		if d := now.Sub(item.StartedAt); d >= 0 {
			return d
		}
	}
	return 0
}

func (r *LiveRenderer) removeActiveLocked(name string) {
	if _, ok := r.active[name]; !ok {
		return
	}
	delete(r.active, name)
	for i, n := range r.activeOrder {
		if n == name {
			r.activeOrder = append(r.activeOrder[:i], r.activeOrder[i+1:]...)
			break
		}
	}
}

func (r *LiveRenderer) hasActiveLocked() bool {
	return len(r.activeOrder) > 0
}

func (r *LiveRenderer) closeGroupLocked(name string) {
	if r.activeGroup != "" && r.activeGroup == name {
		if end := r.dialect.GroupEnd(); end != "" {
			r.writeDirectiveLocked(end)
		}
		r.activeGroup = ""
	}
}

func (r *LiveRenderer) forceCloseGroupLocked() {
	if r.activeGroup != "" {
		if end := r.dialect.GroupEnd(); end != "" {
			r.writeDirectiveLocked(end)
		}
		r.activeGroup = ""
	}
}

func (r *LiveRenderer) clearSpinnerLocked() {
	if !r.spinnerVisible || r.out == nil {
		return
	}
	_, _ = io.WriteString(r.out, ansiClearLine)
	r.spinnerVisible = false
	*r.errAtLineStart = true
	r.screenAtLineStart = true
}

func (r *LiveRenderer) commitLineLocked(line string) {
	if r.out == nil {
		return
	}
	r.clearSpinnerLocked()
	if !*r.errAtLineStart || (r.mode == ProgressModeTTY && !r.screenAtLineStart) {
		_, _ = r.out.Write([]byte{'\n'})
		*r.errAtLineStart = true
		r.screenAtLineStart = true
	}
	_, _ = io.WriteString(r.out, line+"\n")
	*r.errAtLineStart = true
	r.screenAtLineStart = true
	if r.mode == ProgressModeTTY && !r.stopped && r.spinnerArmed && !r.streamPaused && r.hasActiveLocked() {
		r.drawSpinnerLocked()
	}
}

func (r *LiveRenderer) writeDirectiveLocked(line string) {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" || r.out == nil {
		return
	}
	r.clearSpinnerLocked()
	if !*r.errAtLineStart || (r.mode == ProgressModeTTY && !r.screenAtLineStart) {
		_, _ = r.out.Write([]byte{'\n'})
		*r.errAtLineStart = true
		r.screenAtLineStart = true
	}
	_, _ = io.WriteString(r.out, trimmed+"\n")
	*r.errAtLineStart = true
	r.screenAtLineStart = true
}

// WriteDirectiveLine writes a CI workflow directive aligned to column 0 while
// preserving synchronization with the pinned spinner and wrapped streams.
func (r *LiveRenderer) WriteDirectiveLine(line string) error {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" || r.out == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearSpinnerLocked()
	if !*r.errAtLineStart || (r.mode == ProgressModeTTY && !r.screenAtLineStart) {
		if _, err := r.out.Write([]byte{'\n'}); err != nil {
			return err
		}
		*r.errAtLineStart = true
		r.screenAtLineStart = true
	}
	_, err := io.WriteString(r.out, trimmed+"\n")
	*r.errAtLineStart = true
	r.screenAtLineStart = true
	return err
}

func (r *LiveRenderer) drawSpinnerLocked() {
	if r.mode != ProgressModeTTY || r.out == nil || r.stopped || r.quiet || r.streamPaused || !r.hasActiveLocked() {
		return
	}
	line := r.formatSpinnerLineLocked()
	if line == "" {
		return
	}
	_, _ = io.WriteString(r.out, ansiClearLine+line)
	r.spinnerVisible = true
	*r.errAtLineStart = false
	r.screenAtLineStart = false
}

func (r *LiveRenderer) formatSpinnerLineLocked() string {
	frames := unicodeSpinnerFrames
	if r.noColor {
		frames = asciiSpinnerFrames
	}
	frame := frames[r.frameIdx%len(frames)]

	summary := r.buildActiveSummaryLocked()
	if summary == "" {
		return ""
	}
	elapsed := formatProgressElapsed(time.Since(r.startedAt))

	maxWidth := r.fixedWidth
	if maxWidth <= 0 {
		maxWidth = queryTerminalWidth(r.out)
	}
	// Reserve columns for frame + space + space + "(" + elapsed + ")" + 1 trailing guard cell.
	frameWidth := lipgloss.Width(frame)
	reserved := frameWidth + 1 + 1 + len(elapsed) + 2 + 1
	avail := maxWidth - reserved
	if avail <= 0 {
		// Terminal is too narrow for frame + summary + elapsed; fall back to
		// frame + truncated summary, or skip painting if even the frame cannot fit.
		if maxWidth <= frameWidth {
			return ""
		}
		availNoElapsed := maxWidth - frameWidth - 2 // space + 1 trailing guard cell
		if availNoElapsed <= 0 {
			if r.noColor {
				return frame
			}
			return progressSpinnerStyle.Render(frame)
		}
		summary = truncateToWidth(summary, availNoElapsed)
		if r.noColor {
			return frame + " " + summary
		}
		return progressSpinnerStyle.Render(frame) + " " + summary
	}
	summary = truncateToWidth(summary, avail)

	if r.noColor {
		return fmt.Sprintf("%s %s (%s)", frame, summary, elapsed)
	}
	return fmt.Sprintf("%s %s %s",
		progressSpinnerStyle.Render(frame),
		summary,
		progressMutedStyle.Render("("+elapsed+")"),
	)
}

func (r *LiveRenderer) buildActiveSummaryLocked() string {
	if len(r.activeOrder) == 0 {
		return ""
	}

	// Deduplicate expanded forEach iterations so the spinner shows "deploy (2/5)"
	// instead of listing every individual index.
	var labels []string
	seenBase := make(map[string]bool)
	for _, name := range r.activeOrder {
		item := r.active[name]
		if item == nil {
			continue
		}
		if base, ok := parseForEachName(name); ok {
			if seenBase[base] {
				continue
			}
			seenBase[base] = true
			if g, exists := r.forEachGroups[base]; exists && g.total > 0 {
				labels = append(labels, fmt.Sprintf("%s (%d/%d)", base, g.doneCount(), g.total))
			} else {
				labels = append(labels, base)
			}
			continue
		}
		label := item.Name
		if item.ForEachTotal > 0 {
			label = fmt.Sprintf("%s (%d/%d)", label, item.ForEachCompleted, item.ForEachTotal)
		} else if item.RetryMax > 0 && item.RetryAttempt > 0 {
			label = fmt.Sprintf("%s (retry %d/%d)", label, item.RetryAttempt, item.RetryMax)
		}
		labels = append(labels, label)
	}

	done := r.rootDone
	if r.total > 0 && done > r.total {
		done = r.total
	}
	prefix := r.label
	if r.inFinally {
		prefix = "Finally"
	}

	if len(labels) == 1 {
		if r.total > 1 {
			return fmt.Sprintf("%s (%d/%d): %s", prefix, done, r.total, labels[0])
		}
		return fmt.Sprintf("%s: %s", prefix, labels[0])
	}

	const maxShown = 3
	shown := labels
	extra := 0
	if len(labels) > maxShown {
		shown = labels[:maxShown]
		extra = len(labels) - maxShown
	}
	joined := strings.Join(shown, ", ")
	if extra > 0 {
		joined = fmt.Sprintf("%s +%d more", joined, extra)
	}
	if r.total > 0 {
		return fmt.Sprintf("%s (%d/%d): %s", prefix, done, r.total, joined)
	}
	return fmt.Sprintf("%s: %s", prefix, joined)
}

func (r *LiveRenderer) colorEnabled() bool {
	return !r.noColor && (r.mode == ProgressModeTTY || IsTerminalWriter(r.out))
}

func (r *LiveRenderer) formatSuccessLine(body string) string {
	if r.noColor {
		return "[ok] " + body
	}
	if !r.colorEnabled() {
		return "✓ " + body
	}
	return progressSuccessStyle.Render("✓") + " " + body
}

func (r *LiveRenderer) formatErrorLine(body string) string {
	if r.noColor {
		return "[fail] " + body
	}
	if !r.colorEnabled() {
		return "✗ " + body
	}
	icon := progressErrorStyle.Render("✗")
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		lines[i] = progressErrorText.Render(line)
	}
	return icon + " " + strings.Join(lines, "\n")
}

func (r *LiveRenderer) formatSkipLine(body string) string {
	if r.noColor {
		return "[skip] " + body
	}
	if !r.colorEnabled() {
		return "○ " + body
	}
	return progressMutedStyle.Render("○") + " " + body
}

func (r *LiveRenderer) formatCancelLine(body string) string {
	if r.noColor {
		return "[cancel] " + body
	}
	if !r.colorEnabled() {
		return "○ " + body
	}
	return progressMutedStyle.Render("○") + " " + body
}

func (r *LiveRenderer) formatWarnLine(body string) string {
	if r.noColor {
		return "[warn] " + body
	}
	if !r.colorEnabled() {
		return "! " + body
	}
	return progressWarnStyle.Render("!") + " " + body
}

func (r *LiveRenderer) formatHintLine(body string) string {
	text := body
	if !strings.HasPrefix(text, "Hint:") {
		text = "Hint: " + text
	}
	if !r.colorEnabled() {
		return "  " + text
	}
	return "  " + progressMutedStyle.Render(text)
}

// WrapWriter returns a synchronized StreamInterceptor for target bound to r.
// While streamed output is actively written through any wrapped writer, the
// pinned bottom spinner is erased and paused, then reappears automatically
// after the configured stream lull duration (~250ms). Returns nil when target is nil.
func (r *LiveRenderer) WrapWriter(target io.Writer) io.Writer {
	if target == nil {
		return nil
	}
	if existing, ok := target.(*StreamInterceptor); ok && existing.renderer == r {
		return existing
	}
	r.mu.Lock()
	lineStart := r.lineStartForLocked(target)
	r.mu.Unlock()
	return &StreamInterceptor{
		renderer:  r,
		target:    target,
		lineStart: lineStart,
	}
}

func (r *LiveRenderer) lineStartForLocked(target io.Writer) *bool {
	unwrapped := unwrapStreamInterceptor(target)
	if unwrapped != nil && SameUnderlyingWriter(unwrapped, r.out) {
		return r.errAtLineStart
	}
	if unwrapped != nil && isComparableWriter(unwrapped) {
		if ls, ok := r.targetLineStarts[unwrapped]; ok {
			return ls
		}
		ls := true
		r.targetLineStarts[unwrapped] = &ls
		return &ls
	}
	ls := true
	return &ls
}

// StreamInterceptor wraps an io.Writer (such as provider stdout/stderr) to
// serialize concurrent writes with LiveRenderer, erase and pause the pinned
// bottom spinner during active streaming, and resume it automatically after a
// quiet lull.
type StreamInterceptor struct {
	renderer  *LiveRenderer
	target    io.Writer
	lineStart *bool
}

// Write forwards p byte-for-byte to the wrapped target while coordinating with
// LiveRenderer's pinned spinner line.
func (s *StreamInterceptor) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r := s.renderer
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.mode == ProgressModeTTY && !r.stopped {
		r.clearSpinnerLocked()
		r.streamPaused = true
		r.lullSeq++
		seq := r.lullSeq
		if r.lullTimer != nil {
			r.lullTimer.Stop()
		}
		r.lullTimer = time.AfterFunc(r.streamLullDuration, func() {
			r.onStreamLull(seq)
		})
	}

	n, err := s.target.Write(p)
	if n > 0 {
		endedNL := p[n-1] == '\n'
		*s.lineStart = endedNL
		if SameUnderlyingWriter(s.target, r.out) || (IsTerminalWriter(s.target) && IsTerminalWriter(r.out)) {
			r.screenAtLineStart = endedNL
		}
	}
	return n, err
}

// WriteDirectiveLine writes a CI workflow directive aligned to column 0 while
// holding the renderer lock so it never interleaves mid-line with streamed output.
func (s *StreamInterceptor) WriteDirectiveLine(line string) error {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return nil
	}
	r := s.renderer
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.mode == ProgressModeTTY && !r.stopped {
		r.clearSpinnerLocked()
	}
	sharesScreen := SameUnderlyingWriter(s.target, r.out) || (IsTerminalWriter(s.target) && IsTerminalWriter(r.out))
	if dlw, ok := s.target.(interface{ WriteDirectiveLine(string) error }); ok {
		if err := dlw.WriteDirectiveLine(trimmed); err != nil {
			return err
		}
		*s.lineStart = true
		if sharesScreen {
			r.screenAtLineStart = true
		}
		return nil
	}
	needNL := !*s.lineStart || (r.mode == ProgressModeTTY && sharesScreen && !r.screenAtLineStart)
	if needNL {
		if _, err := s.target.Write([]byte{'\n'}); err != nil {
			return err
		}
		*s.lineStart = true
		if sharesScreen {
			r.screenAtLineStart = true
		}
	}
	targetLine := trimmed + "\n"
	n, err := io.WriteString(s.target, targetLine)
	if n > 0 {
		endedNL := targetLine[n-1] == '\n'
		*s.lineStart = endedNL
		if sharesScreen {
			r.screenAtLineStart = endedNL
		}
	}
	return err
}

func (r *LiveRenderer) onStreamLull(seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.lullSeq != seq {
		return
	}
	r.streamPaused = false
	if r.mode == ProgressModeTTY && r.spinnerArmed && r.hasActiveLocked() {
		if !r.screenAtLineStart && r.out != nil {
			_, _ = r.out.Write([]byte{'\n'})
			*r.errAtLineStart = true
			r.screenAtLineStart = true
		}
		r.drawSpinnerLocked()
	}
}

func isComparableWriter(w io.Writer) bool {
	if w == nil {
		return false
	}
	t := reflect.TypeOf(w)
	return t != nil && t.Comparable()
}

func isNestedItem(name string) bool {
	return strings.HasPrefix(name, "[solution:")
}

// SameUnderlyingWriter reports whether two io.Writer values refer to the same
// comparable writer instance, unwrapping StreamInterceptor layers if present.
func SameUnderlyingWriter(a, b io.Writer) bool {
	a = unwrapStreamInterceptor(a)
	b = unwrapStreamInterceptor(b)
	if a == nil || b == nil {
		return false
	}
	ta := reflect.TypeOf(a)
	tb := reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

func unwrapStreamInterceptor(w io.Writer) io.Writer {
	for {
		si, ok := w.(*StreamInterceptor)
		if !ok {
			return w
		}
		w = si.target
	}
}

// parseForEachName extracts the base action name from an expanded forEach
// iteration name such as "deploy[0]" or "[solution:sub] deploy[12]".
func parseForEachName(name string) (string, bool) {
	if !strings.HasSuffix(name, "]") {
		return "", false
	}
	openIdx := strings.LastIndexByte(name, '[')
	if openIdx <= 0 || openIdx >= len(name)-2 {
		return "", false
	}
	for i := openIdx + 1; i < len(name)-1; i++ {
		if name[i] < '0' || name[i] > '9' {
			return "", false
		}
	}
	return name[:openIdx], true
}

func formatProgressElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func truncateToWidth(s string, maxWidth int) string {
	if maxWidth <= 0 || lipgloss.Width(s) <= maxWidth {
		return s
	}
	const ellipsis = "..."
	if maxWidth <= len(ellipsis) {
		return ellipsis[:maxWidth]
	}
	target := maxWidth - len(ellipsis)
	var b strings.Builder
	width := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if width+rw > target {
			break
		}
		b.WriteRune(r)
		width += rw
	}
	return b.String() + ellipsis
}
