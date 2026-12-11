package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	appmodel "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/model"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/service/cpa"
	"github.com/seakee/cpa-manager-plus/apps/manager-server/internal/usage"
)

const (
	// stateLoadTimeout bounds the state and settings reads at construction.
	stateLoadTimeout = 10 * time.Second
	// maxSendErrorRunes bounds a send error kept in history and status.
	maxSendErrorRunes = 300
	// errCPANotConfigured is the status poll error while no CPA connection
	// is configured.
	errCPANotConfigured = "CPA connection is not configured"
	// errRoutingPollPrefix prefixes a routing poll error in the status when
	// the credentials poll succeeded.
	errRoutingPollPrefix = "routing profiles: "
)

// allKinds lists every alert kind the service reconciles, in apply order.
var allKinds = []string{KindDown, KindCapacity, KindForecast, KindFallback, KindCPAUnreachable}

// Store is the persistence the service needs; setting.Repository implements
// it. State is opaque JSON owned by the service.
type Store interface {
	LoadAlertSettings(ctx context.Context) (appmodel.AlertSettings, bool, error)
	SaveAlertSettings(ctx context.Context, settings appmodel.AlertSettings) error
	LoadAlertState(ctx context.Context) ([]byte, error)
	SaveAlertState(ctx context.Context, data []byte) error
}

// SetupResolver resolves the CPA connection: environment first, then the
// manager config stored in the DB, then the legacy setup.
// managerconfig.Service implements it.
type SetupResolver interface {
	ResolveSetup(ctx context.Context) (appmodel.Setup, bool, error)
}

// NotifierFactory builds the notifier for the given settings. It is called
// per send round, so a changed token or chat id takes effect at once.
type NotifierFactory func(settings appmodel.AlertSettings) Notifier

// LastSend is the outcome of the latest delivery attempt, alert or test.
type LastSend struct {
	AtMS  int64  `json:"at_ms"`
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// StatusForecast is the latest forecast of one provider's pool. State is
// ok, not_within_horizon or insufficient_data; EtaMS is set only for ok.
type StatusForecast struct {
	State                    string  `json:"state"`
	EtaMS                    int64   `json:"eta_ms"`
	RemainingWeightedPercent float64 `json:"remaining_weighted_percent"`
	BurnPerHour              float64 `json:"burn_per_hour"`
}

// StatusForecasts holds the latest forecast per provider.
type StatusForecasts struct {
	Claude StatusForecast `json:"claude"`
	Codex  StatusForecast `json:"codex"`
}

// StatusHistoryEntry is one recent transition and its delivery outcome.
type StatusHistoryEntry struct {
	AtMS       int64  `json:"at_ms"`
	Key        string `json:"key"`
	Kind       string `json:"kind"`
	Severity   string `json:"severity"`
	Transition string `json:"transition"`
	Sent       bool   `json:"sent"`
	SendError  string `json:"send_error"`
}

// StatusFiring is one firing condition in the public status.
type StatusFiring struct {
	Key       string    `json:"key"`
	Kind      string    `json:"kind"`
	Severity  string    `json:"severity"`
	FiredAtMS int64     `json:"fired_at_ms"`
	Data      AlertData `json:"data"`
}

// Status is the public alerting status. It never carries a secret: labels,
// keys and allowlisted error texts only.
type Status struct {
	Firing []StatusFiring `json:"firing"`
	// History holds the last 50 transitions, newest first.
	History  []StatusHistoryEntry `json:"history"`
	Forecast StatusForecasts      `json:"forecast"`
	// PendingCount is the number of transitions waiting for delivery.
	PendingCount int `json:"pending_count"`
	// LastPollAtMS is the time of the latest successful CPA poll, 0 if none.
	LastPollAtMS  int64    `json:"last_poll_at_ms"`
	LastPollError string   `json:"last_poll_error"`
	LastSend      LastSend `json:"last_send"`
}

// Service evaluates the detectors, deduplicates their conditions in the
// engine and delivers the transitions. One Tick is a full evaluation round.
//
// Locking:
//   - settingsMu serialises settings saves. A retried state read installs
//     under it, so it never sees a save between its write and its
//     bookkeeping. Lock order: settingsMu before stateMu.
//   - tickMu serialises ticks and the retried state read.
//   - stateMu guards the engine, the forecaster, the reachability tracker and
//     the status fields. It is released around CPA and notifier I/O so Status
//     never waits on the network. Besides ticks, only a settings save (which
//     drops the queue of a switch turned off) and StopAndWait change the
//     engine.
//   - detectorMu guards the event-fed detectors (down, fallback), the
//     settings copy they use, the CPA their state belongs to and the events
//     kept for a later replay (while the saved state is unread, or consumed
//     from another CPA). Lock order: stateMu before detectorMu.
//   - holdsMu guards the Telegram retry_after holds. No other lock is taken
//     under it, and both a test send and a delivery settle their hold right
//     after Telegram answers, without stateMu: the hold waits for no state
//     write (the round sees a test's hold before its next message), and a
//     hold change applied after a newer one of the same bot and chat is
//     ignored.
//   - runMu guards the Run lifecycle fields.
//
// Persistence: a transition is sent only once it is saved as pending, and
// each delivery is saved before the next send, so a crash repeats at most the
// one message whose ack was not saved yet.
type Service struct {
	store       Store
	resolver    SetupResolver
	cpa         *CPAClient
	newNotifier NotifierFactory
	now         func() time.Time
	// loc is the zone of the times in messages; nil means the server zone.
	loc *time.Location

	// settingsMu serialises the load-merge-save of a settings change and its
	// bookkeeping.
	settingsMu sync.Mutex
	// settingsGeneration grows with every saved settings change. A send
	// round stops when it moved since the round loaded its settings, so a
	// new chat or a disable takes effect before the next message.
	settingsGeneration atomic.Uint64
	tickMu             sync.Mutex

	stateMu sync.Mutex
	// stateLoaded is false while the saved state could not be read. Nothing
	// is evaluated or written until a later read succeeds, so a passing read
	// failure never replaces the saved queue, firing keys and history.
	stateLoaded bool
	// deferredSuppress holds the kinds (with the reason) a settings save
	// turned off before the saved state was read; they are suppressed once
	// it is.
	deferredSuppress map[string]string
	// startRevision is the settings revision at process start, known once
	// revisionKnown is set: from the settings read at start, else from the
	// first save or the retried state read. A saved state that reflects an
	// older revision missed a save of the previous run.
	startRevision int64
	revisionKnown bool
	// settingsRevision is the newest settings revision this process knows;
	// the state records it as the revision it reflects.
	settingsRevision int64
	// engine also holds the kinds whose next valid evaluation is adopted
	// silently: all of them on a start without saved state, after enabling
	// and on a CPA change, and a kind whose toggle is off.
	engine     *Engine
	forecaster *Forecaster
	reach      CPAReachability
	// enabledLastTick is whether alerts were enabled on the previous tick; a
	// tick that finds them newly enabled adopts every kind.
	enabledLastTick bool
	// unconfigured is set while no CPA connection is configured.
	unconfigured bool
	routingError string
	lastSend     LastSend
	// lastPollAttempt is the time of the latest CPA poll, failed or not.
	lastPollAttempt time.Time
	// closed is set by StopAndWait's final write; no write follows it.
	closed bool

	holdsMu sync.Mutex
	// holds hold alert deliveries back while a Telegram retry_after runs,
	// so a long flood wait is not hit on every round.
	holds sendHolds

	detectorMu sync.Mutex
	down       *DownDetector
	fallback   *FallbackDetector
	// detectorSettings is the copy of the settings the event-fed detectors
	// use between ticks; a settings save and every enabled tick refresh it.
	// Until detectorSettingsKnown is set (the settings read at start failed
	// and neither happened yet) it holds the defaults.
	detectorSettings      appmodel.AlertSettings
	detectorSettingsKnown bool
	// preRead keeps the events consumed while the saved state is unread, for
	// installStateLocked to replay into the restored detectors; it is nil
	// once the state is installed.
	preRead *preReadBuffer
	// detectorBaseURL is the CPA base URL the detector state belongs to: the
	// one the latest round resolved, else the restored state's, else (no
	// round recorded one yet) that of the first events observed; "" before
	// any is known. The engine saves it with the detector state.
	detectorBaseURL string
	// otherCPA keeps, instead of observing them, the events consumed from
	// another CPA than detectorBaseURL: the collector switches to a new CPA
	// before the round that resets the detectors, which replays the new
	// CPA's events after the reset rather than lose them, and a late batch
	// of the old CPA must not reach the new one's detectors. They are saved
	// with the detector state. nil when there are none.
	otherCPA *preReadBuffer
	// intakeSeq numbers the event batches consumed; a round reads it before
	// resolving the connection, so it keeps the other CPAs' events consumed
	// after that for the next round.
	intakeSeq uint64

	// wake (capacity 1) wakes Run; pollRequested asks the woken round to
	// poll CPA regardless of the last poll's age.
	wake          chan struct{}
	pollRequested atomic.Bool
	// stopCh is closed by StopAndWait.
	stopCh     chan struct{}
	runMu      sync.Mutex
	stopped    bool
	runDone    chan struct{}
	cancelWork context.CancelFunc
	// afterTick, when set (tests), runs after every round of Run.
	afterTick func()
}

// New builds the service and restores its persisted state. A telegramBaseURL
// of "" means DefaultTelegramBaseURL. Alerts stay off until settings enable
// them.
func New(store Store, resolver SetupResolver, telegramBaseURL string) *Service {
	s := newService(store, resolver, func(settings appmodel.AlertSettings) Notifier {
		return NewTelegramNotifier(telegramBaseURL, settings.BotToken, settings.ChatID)
	}, time.Now)
	s.restore()
	return s
}

// newService builds an unrestored service; tests use it to inject the
// notifier and the clock before calling restore.
func newService(store Store, resolver SetupResolver, newNotifier NotifierFactory, now func() time.Time) *Service {
	return &Service{
		store:            store,
		resolver:         resolver,
		cpa:              NewCPAClient(nil),
		newNotifier:      newNotifier,
		now:              now,
		engine:           NewEngine(State{}),
		forecaster:       NewForecaster(),
		down:             NewDownDetector(DownState{}),
		fallback:         NewFallbackDetector(FallbackState{}),
		detectorSettings: defaultSettings(),
		preRead:          &preReadBuffer{},
		wake:             make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
	}
}

// restore loads the engine and detector state and the settings. Without a
// saved state, or with an unreadable one, every kind is adopted silently on
// its first valid evaluation, so conditions that are already true are not
// announced. When either read fails, every tick retries the state read before
// doing anything else: the state is installed only with the settings
// revision it is checked against.
func (s *Service) restore() {
	ctx, cancel := context.WithTimeout(context.Background(), stateLoadTimeout)
	defer cancel()

	raw, loadErr := s.store.LoadAlertState(ctx)
	// A process that starts with alerts enabled continues where the saved
	// state left off; one that starts disabled adopts on enabling.
	settings, settingsErr := loadSettings(ctx, s.store)

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if settingsErr != nil {
		log.Printf("[alerts] loading the alert settings at start failed; the state is read before the first evaluation: %v", settingsErr)
		s.enabledLastTick = true
		return
	}
	s.startRevision, s.revisionKnown, s.settingsRevision = settings.Revision, true, settings.Revision
	s.enabledLastTick = active(settings)
	s.detectorMu.Lock()
	s.detectorSettings, s.detectorSettingsKnown = settings, true
	s.detectorMu.Unlock()
	if loadErr != nil {
		log.Printf("[alerts] loading the alert state failed; retrying before the first evaluation: %v", loadErr)
		return
	}
	s.installStateLocked(decodeState(raw), settings)
}

// ensureStateLoaded retries the state read that failed at construction;
// settings are the ones the round loaded. The read runs without stateMu and
// detectorMu, so a slow store holds neither Status nor the collector's event
// intake; tickMu keeps it the only read of the rounds.
func (s *Service) ensureStateLoaded(ctx context.Context, settings appmodel.AlertSettings) error {
	if s.isStateLoaded() {
		return nil
	}
	raw, err := s.store.LoadAlertState(ctx)
	if err != nil {
		return fmt.Errorf("loading the alert state: %w", err)
	}
	saved := decodeState(raw)
	s.settingsMu.Lock()
	s.installReadState(saved, settings)
	s.settingsMu.Unlock()
	return nil
}

// loadStateBeforeStop retries, once, a state read that failed so far, for
// StopAndWait's final write: the events kept since the start are replayed
// into the restored detectors and saved instead of lost, since the collector
// never sends them again. It waits for a settings save in progress only until
// ctx is done: that save's store write may be what is stuck. When the state
// stays unread the final write is skipped; the error is then the read's, or
// ctx's when the wait was given up, if events were kept (they are lost).
// With none kept, the saved state is still the current one.
func (s *Service) loadStateBeforeStop(ctx context.Context) error {
	if s.isStateLoaded() {
		return nil
	}
	settings, err := loadSettings(ctx, s.store)
	var raw []byte
	if err == nil {
		raw, err = s.store.LoadAlertState(ctx)
	}
	if err != nil {
		return s.keptEventsLost(fmt.Errorf("reading the alert state before the final write: %w", err))
	}
	saved := decodeState(raw)
	for !s.settingsMu.TryLock() {
		select {
		case <-ctx.Done():
			return s.keptEventsLost(fmt.Errorf("waiting for a settings save before the final write: %w", ctx.Err()))
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer s.settingsMu.Unlock()
	s.installReadState(saved, settings)
	return nil
}

// keptEventsLost logs that the state stays unread at shutdown and returns
// err when events were kept for the replay after the read: they are lost.
func (s *Service) keptEventsLost(err error) error {
	s.detectorMu.Lock()
	kept := 0
	if s.preRead != nil {
		kept = len(s.preRead.events)
	}
	s.detectorMu.Unlock()
	if kept == 0 {
		log.Printf("[alerts] the alert state is still unread at shutdown; no events were kept since the start: %v", err)
		return nil
	}
	log.Printf("[alerts] the alert state is still unread at shutdown; %d event(s) kept since the start are not saved: %v", kept, err)
	return err
}

// isStateLoaded reports whether the saved state was read.
func (s *Service) isStateLoaded() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.stateLoaded
}

// installReadState installs a state read after the start with settings,
// unless another read was installed meanwhile (that of a round StopAndWait
// gave up on). Under settingsMu every save that wrote the settings has also
// recorded its revision: without one, settings are those at start. Caller
// holds settingsMu.
func (s *Service) installReadState(saved savedState, settings appmodel.AlertSettings) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if s.stateLoaded {
		return
	}
	if !s.revisionKnown {
		s.startRevision, s.revisionKnown, s.settingsRevision = settings.Revision, true, settings.Revision
	}
	s.installStateLocked(saved, settings)
	log.Printf("[alerts] the alert state was loaded")
}

// savedState is a state read from the store. fresh means nothing usable was
// saved: every kind adopts silently.
type savedState struct {
	engine   *Engine
	down     DownState
	fallback FallbackState
	// otherCPA holds the events kept from another CPA than the state's.
	otherCPA []keptEvent
	fresh    bool
}

// decodeState decodes a state read from the store. A missing or unreadable
// state is fresh.
func decodeState(raw []byte) savedState {
	if len(raw) == 0 {
		return savedState{fresh: true}
	}
	var state State
	if err := json.Unmarshal(raw, &state); err != nil {
		log.Printf("[alerts] the stored alert state is unreadable; starting without it")
		return savedState{fresh: true}
	}
	saved := savedState{engine: NewEngine(state)}
	if err := saved.engine.DetectorState(downDetectorName, &saved.down); err != nil {
		log.Printf("[alerts] the stored down detector state is unreadable; it starts empty")
		saved.down = DownState{}
	}
	if err := saved.engine.DetectorState(fallbackDetectorName, &saved.fallback); err != nil {
		log.Printf("[alerts] the stored fallback detector state is unreadable; it starts empty")
		saved.fallback = FallbackState{}
	}
	if err := saved.engine.DetectorState(otherCPAStateName, &saved.otherCPA); err != nil {
		log.Printf("[alerts] the stored events of another CPA are unreadable; they are left out")
		saved.otherCPA = nil
	}
	return saved
}

// installStateLocked installs a state read from the store with settings.
// Events consumed before it was read are replayed into the restored detectors
// in consumed order, each with its consume time and the fallback quiet window
// in force then (that of settings when none was known), rather than lost: the
// collector never sends them again. Those consumed from another CPA than the
// restored state's (or, when no round recorded one, than the CPA of the
// newest of them) are not replayed but kept, after the saved ones, for the
// round that switches to it, which resets the detectors. Kinds a settings save turned off
// meanwhile are suppressed. A state that reflects an older settings revision
// than the one at start missed a save of the previous run, whose write failed
// or never came: that save may have turned alerts or a kind off and on again,
// so the queue is dropped and every kind adopts silently. Caller holds
// stateMu; startRevision is known.
func (s *Service) installStateLocked(saved savedState, settings appmodel.AlertSettings) {
	s.stateLoaded = true
	if saved.fresh {
		s.adoptAll()
	} else {
		s.engine = saved.engine
	}
	s.detectorMu.Lock()
	if !saved.fresh {
		s.down = NewDownDetector(saved.down)
		s.fallback = NewFallbackDetector(saved.fallback)
	}
	s.detectorBaseURL = s.engine.CPABaseURL()
	s.otherCPA = restoreKept(saved.otherCPA)
	if s.preRead != nil {
		if s.detectorBaseURL == "" {
			s.detectorBaseURL = s.preRead.lastSource()
		}
		quiet := fallbackQuiet(settings)
		s.otherCPA = joinBuffers(s.otherCPA, s.preRead.takeOtherThan(s.detectorBaseURL, quiet))
		s.preRead.replay(s.down, s.fallback, quiet)
		s.preRead = nil
	}
	s.detectorMu.Unlock()
	for _, kind := range sortedKeys(s.deferredSuppress) {
		if n := s.suppressLocked(s.deferredSuppress[kind], kind); n > 0 {
			log.Printf("[alerts] dropped %d undelivered %s alert(s) turned off before the state was read", n, kind)
		}
	}
	s.deferredSuppress = nil
	if !saved.fresh && s.engine.SettingsRevision() < s.startRevision {
		n := s.suppressLocked(PendingSettingsUnsavedError, allKinds...)
		log.Printf("[alerts] the saved alert state predates a settings change; dropped %d undelivered alert(s) and adopting afresh", n)
	}
	s.engine.SetSettingsRevision(s.settingsRevision)
}

// Settings returns the public view of the stored settings.
func (s *Service) Settings(ctx context.Context) (SettingsView, error) {
	settings, err := loadSettings(ctx, s.store)
	if err != nil {
		return SettingsView{}, err
	}
	return viewSettings(settings), nil
}

// SaveSettings validates and saves a settings change and returns the saved
// view. A rejected change is a *SettingsError; a stale revision is
// ErrSettingsChanged. A round in progress neither evaluates nor sends with
// the settings it loaded before, and Run is woken for a round that polls with
// the new ones, so the change takes effect at once.
//
// A switch saved off (alerts, or one kind) drops the undelivered messages it
// covers and marks its kinds for silent adoption at once, in the persisted
// state: turning it back on before any round saw it off, or across a
// restart, still starts afresh instead of sending the old queue. The state
// also records the saved revision; when its write fails, or the state was not
// read yet, a restart finds the state older than the settings and drops the
// queue then. The event-fed detectors use the new settings at once.
func (s *Service) SaveSettings(ctx context.Context, in SettingsInput) (SettingsView, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	saved, err := saveSettings(ctx, s.store, in)
	if err != nil {
		return SettingsView{}, err
	}
	s.stateMu.Lock()
	s.detectorMu.Lock()
	// A round that loaded the settings before this save leaves the
	// detector copy alone once the generation moved.
	s.settingsGeneration.Add(1)
	s.detectorSettings, s.detectorSettingsKnown = saved, true
	s.detectorMu.Unlock()
	if !s.revisionKnown {
		s.startRevision, s.revisionKnown = saved.Revision-1, true
	}
	s.settingsRevision = saved.Revision
	if s.stateLoaded {
		s.engine.SetSettingsRevision(saved.Revision)
	}
	if !active(saved) {
		s.enabledLastTick = false
		if n := s.suppressLocked(PendingAlertsDisabledError, allKinds...); n > 0 {
			log.Printf("[alerts] dropped %d undelivered alert(s): alerts were turned off", n)
		}
	} else {
		for _, kind := range allKinds {
			if kindEnabled(saved, kind) {
				continue
			}
			if n := s.suppressLocked(PendingKindDisabledError, kind); n > 0 {
				log.Printf("[alerts] dropped %d undelivered %s alert(s): the kind was turned off", n, kind)
			}
		}
	}
	// A failed write is logged and retried by the next round's write, or by
	// StopAndWait's final one: the write is cancelled once StopAndWait
	// starts, so a stalled store does not hold stateMu past its deadline.
	writeCtx, cancelWrite := s.untilStopped(ctx)
	_ = s.persistLocked(writeCtx)
	cancelWrite()
	s.stateMu.Unlock()
	s.signal(true)
	return viewSettings(saved), nil
}

// untilStopped returns ctx, also cancelled once StopAndWait starts.
func (s *Service) untilStopped(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-s.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// suppressLocked drops the undelivered messages of kinds, recording reason in
// history, and marks the kinds for silent adoption: what was queued no longer
// describes what their next evaluation adopts. Before the saved state was
// read, the kinds are suppressed once it is. It returns the number of dropped
// messages. Caller holds stateMu.
func (s *Service) suppressLocked(reason string, kinds ...string) int {
	if !s.stateLoaded {
		if s.deferredSuppress == nil {
			s.deferredSuppress = make(map[string]string, len(kinds))
		}
		for _, kind := range kinds {
			s.deferredSuppress[kind] = reason
		}
		return 0
	}
	n := 0
	for _, kind := range kinds {
		n += s.engine.SupersedePending(kind, reason)
	}
	s.engine.MarkForAdoption(kinds...)
	return n
}

// Tick runs one evaluation round:
//  1. load the settings; stop when alerts are disabled or unconfigured;
//  2. resolve the CPA connection; a changed base URL clears every cache;
//  3. poll the credentials and the routing profiles;
//  4. record the forecast samples;
//  5. build the conditions per kind;
//  6. apply the kinds whose data is valid and whose toggle is on (adopting
//     silently where a kind is due for adoption);
//  7. persist, then send the pending transitions oldest first (nothing is
//     sent when that write failed);
//  8. persist the state when it changed.
//
// A state that could not be read at construction is read first; until that
// succeeds the round does nothing. A round whose settings were saved over
// before step 5 stops there; the save wakes the next one. The returned error
// is a state read, settings, resolver or persistence failure; CPA poll and
// send failures are recorded in the status instead.
func (s *Service) Tick(ctx context.Context) error {
	return s.tick(ctx, true)
}

// tick is Tick; with poll false the round evaluates the event-fed kinds
// from the cached data without a new CPA poll.
func (s *Service) tick(ctx context.Context, poll bool) error {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()

	// Read before the settings: a save after this point stops the round.
	generation := s.settingsGeneration.Load()
	settings, err := loadSettings(ctx, s.store)
	if err != nil {
		return err
	}
	if !active(settings) {
		s.stateMu.Lock()
		s.enabledLastTick = false
		s.reach.Pause()
		s.stateMu.Unlock()
		return nil
	}
	s.detectorMu.Lock()
	// Published before the state read is retried: the events kept while it
	// fails record the quiet window in force, not an unknown one that a
	// later save would stand in for. A save since the settings were loaded
	// installed newer ones: keep them.
	if s.settingsGeneration.Load() == generation {
		s.detectorSettings, s.detectorSettingsKnown = settings, true
	}
	s.detectorMu.Unlock()
	if err := s.ensureStateLoaded(ctx, settings); err != nil {
		return err
	}

	// Read before resolving: the other CPAs' events consumed after it may
	// follow a connection this round does not see yet.
	s.detectorMu.Lock()
	intakeMark := s.intakeSeq
	s.detectorMu.Unlock()
	setup, ok, err := s.resolver.ResolveSetup(ctx)
	if err != nil {
		return fmt.Errorf("resolving the CPA connection: %w", err)
	}
	baseURL, managementKey := connectionOf(setup, ok)
	if baseURL == "" {
		s.stateMu.Lock()
		s.unconfigured = true
		s.reach.Pause()
		s.stateMu.Unlock()
		return nil
	}

	now := s.now()
	s.stateMu.Lock()
	s.unconfigured = false
	if !s.enabledLastTick {
		// Turning alerts on starts afresh: conditions true now are adopted
		// silently, and messages queued before they were turned off would
		// describe a state the adoption has replaced.
		if n := s.suppressLocked(PendingSupersededError, allKinds...); n > 0 {
			log.Printf("[alerts] dropped %d undelivered alert(s) queued before alerts were turned off", n)
		}
		s.enabledLastTick = true
	}
	s.switchBaseURL(now, baseURL, intakeMark)
	s.stateMu.Unlock()

	var credentials []CredentialState
	var credErr error
	if poll {
		var routing RoutingState
		var routingErr error
		credentials, credErr = s.cpa.FetchCredentials(ctx, baseURL, managementKey)
		if credErr == nil {
			routing, routingErr = s.cpa.FetchRouting(ctx, baseURL, managementKey)
		}
		now = s.now()
		s.recordPoll(now, credentials, credErr, routing, routingErr)
	}

	s.stateMu.Lock()
	if s.settingsGeneration.Load() != generation {
		// The settings were saved while this round polled: evaluated with
		// the ones it loaded, it could queue an alert the new thresholds or
		// switches rule out. The save woke Run for a round with the new ones.
		s.stateMu.Unlock()
		return nil
	}
	s.evaluate(now, settings, credentials, poll && credErr == nil)
	err = s.persistLocked(ctx)
	s.stateMu.Unlock()
	if err != nil {
		// A transition is sent only once it is saved as pending: after a
		// crash, the restored state must know the alert it announced. The
		// next round saves and sends it.
		return err
	}

	if err := s.deliver(ctx, settings, generation, baseURL); err != nil {
		return err
	}

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.persistLocked(ctx)
}

// connectionOf returns the normalised base URL and the management key of a
// resolved setup; both are "" while no usable connection is configured.
func connectionOf(setup appmodel.Setup, ok bool) (baseURL, managementKey string) {
	baseURL = cpa.NormalizeBaseURL(setup.CPAUpstreamURL)
	managementKey = strings.TrimSpace(setup.ManagementKey)
	if !ok || baseURL == "" || managementKey == "" {
		return "", ""
	}
	return baseURL, managementKey
}

// connectionMoved reports whether the CPA connection no longer resolves to
// baseURL, the one a round evaluated: its undelivered alerts may be about a
// CPA the next round drops them for.
func (s *Service) connectionMoved(ctx context.Context, baseURL string) (bool, error) {
	setup, ok, err := s.resolver.ResolveSetup(ctx)
	if err != nil {
		return false, fmt.Errorf("resolving the CPA connection: %w", err)
	}
	current, _ := connectionOf(setup, ok)
	return current != baseURL, nil
}

// switchBaseURL records the CPA base URL the state belongs to. When it
// changed, routing, samples and detector caches are dropped, the old CPA's
// firing keys are dropped silently and every kind is adopted silently on its
// next valid evaluation: conditions of the old CPA must neither resolve, nor
// carry over as messages, nor stay among the current alerts until then (the
// forecast may take an hour to become valid). The detectors are also reset
// when they took another CPA's events before any round recorded one. The
// events of other CPAs kept meanwhile are settled (preReadBuffer.settle):
// those of baseURL are replayed into the reset detectors, and those of
// another CPA stay only when consumed after intakeMark, the intake the round
// read before resolving. The new URL, the detector state and what is left of
// the kept events are copied into the engine at once, so a write before this
// round evaluates (a settings save) neither saves the old CPA's detector state
// as the new one's nor saves back kept events the settle dropped or replayed.
// Caller holds stateMu.
func (s *Service) switchBaseURL(now time.Time, baseURL string, intakeMark uint64) {
	previous := s.engine.CPABaseURL()
	changed := previous != "" && previous != baseURL
	if changed {
		log.Printf("[alerts] the CPA connection changed; alert caches were cleared")
		if n := s.suppressLocked(PendingCPAChangedError, allKinds...); n > 0 {
			log.Printf("[alerts] dropped %d undelivered alert(s) about the previous CPA connection", n)
		}
		for _, kind := range allKinds {
			s.engine.AdoptSilently(now, kind, nil)
		}
		s.forecaster.Reset()
		s.reach = CPAReachability{}
		s.routingError = ""
	}
	s.detectorMu.Lock()
	reset := changed || fromAnotherCPA(baseURL, s.detectorBaseURL)
	if reset {
		s.down.Reset()
		s.fallback.Reset()
	}
	settled := s.otherCPA != nil
	if settled {
		s.otherCPA = s.otherCPA.settle(baseURL, intakeMark, s.down, s.fallback, fallbackQuiet(s.detectorSettings))
	}
	s.detectorBaseURL = baseURL
	s.detectorMu.Unlock()
	if reset || settled || previous != baseURL {
		s.syncDetectorStateLocked()
	}
}

// recordPoll stores the outcome of one CPA poll.
func (s *Service) recordPoll(now time.Time, credentials []CredentialState, credErr error, routing RoutingState, routingErr error) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.lastPollAttempt = now
	s.reach.RecordPoll(now, credErr)
	if credErr != nil {
		log.Printf("[alerts] CPA poll failed: %s", s.reach.LastError())
		return
	}
	s.forecaster.Record(now, credentials)
	s.routingError = ""
	if routingErr != nil {
		s.routingError = errRoutingPollPrefix + safePollError(routingErr)
		log.Printf("[alerts] CPA routing poll failed: %s", s.routingError)
	}

	s.detectorMu.Lock()
	defer s.detectorMu.Unlock()
	s.down.Prune(now, credentials)
	if routingErr == nil {
		s.fallback.SetRouting(routing)
	}
}

// evaluate builds the conditions of every kind and reconciles the valid ones
// in the engine. polled reports a successful credentials poll on this tick:
// only then are the poll-based kinds (capacity, forecast) valid. Caller holds
// stateMu.
func (s *Service) evaluate(now time.Time, settings appmodel.AlertSettings, credentials []CredentialState, polled bool) {
	type evaluation struct {
		conditions []Condition
		valid      bool
	}
	results := make(map[string]evaluation, len(allKinds))

	s.detectorMu.Lock()
	results[KindDown] = evaluation{conditions: s.down.Conditions(now, settings), valid: true}
	results[KindFallback] = evaluation{conditions: s.fallback.Conditions(now, settings), valid: true}
	s.detectorMu.Unlock()
	s.syncDetectorStateLocked()

	// cpa_unreachable fires only once an outage is five minutes old, and only
	// a successful poll ends it: while polls fail for less than that the kind
	// is not applied, so a key restored from before a restart is not resolved
	// by the new process's first failed poll. A pending adoption applies at
	// once (nothing firing), so an outage that spans the start is announced.
	reachConditions := s.reach.Conditions(now)
	results[KindCPAUnreachable] = evaluation{
		conditions: reachConditions,
		valid: s.engine.AdoptionDue(KindCPAUnreachable) || len(reachConditions) > 0 ||
			(!s.reach.Failing() && !s.reach.LastSuccess().IsZero()),
	}
	if polled {
		results[KindCapacity] = evaluation{conditions: CapacityConditions(now, settings, credentials), valid: true}
		horizon := time.Duration(settings.ForecastHorizonHours) * time.Hour
		conditions, ok := s.forecaster.Evaluate(now, credentials, horizon, s.engine.IsFiring)
		results[KindForecast] = evaluation{conditions: conditions, valid: ok}
	}

	for _, kind := range allKinds {
		if !kindEnabled(settings, kind) {
			// A kind that is off forgets its firing keys and its undelivered
			// messages, and adopts silently once it is back on.
			s.engine.AdoptSilently(now, kind, nil)
			if n := s.suppressLocked(PendingKindDisabledError, kind); n > 0 {
				log.Printf("[alerts] dropped %d undelivered %s alert(s): the kind was turned off", n, kind)
			}
			continue
		}
		result := results[kind]
		if !result.valid {
			continue
		}
		if s.engine.AdoptionDue(kind) {
			s.engine.AdoptSilently(now, kind, result.conditions)
			s.engine.ClearAdoption(kind)
			continue
		}
		s.engine.Apply(now, kind, result.conditions)
	}
}

// deliver sends the pending transitions oldest first. Every pending entry was
// persisted before this round, and each delivery is saved before the next
// send. A failed send stops the round: the rest keep their order and are
// retried on the next tick. The round also stops before its next message once
// the settings were saved after the round loaded them (generation), while a
// Telegram retry_after holds its bot and chat (checked before every message:
// a test send may have got one meanwhile), or once the CPA connection no
// longer resolves to baseURL, the one the round evaluated: the next round,
// woken at once, drops the old CPA's alerts instead of this one sending them.
// The connection is resolved before the other two checks, which are in
// memory, so a save or a hold during the lookup still stops the message.
// ExpirePending gives up on a transition once it is 24 h old. The error is a
// persistence or connection resolve failure.
func (s *Service) deliver(ctx context.Context, settings appmodel.AlertSettings, generation uint64, baseURL string) error {
	s.stateMu.Lock()
	for _, expired := range s.engine.ExpirePending(s.now()) {
		log.Printf("[alerts] gave up delivering %s %s after 24 h", expired.Transition.Key, expired.Transition.Type)
	}
	pending := s.engine.Pending()
	s.stateMu.Unlock()
	if len(pending) == 0 {
		return nil
	}

	notifier := s.newNotifier(settings)
	for _, p := range pending {
		// The connection is resolved first: the lookup may wait on the
		// store, and a settings save or a retry_after hold that comes
		// meanwhile must still stop this message.
		if moved, err := s.connectionMoved(ctx, baseURL); err != nil {
			return err
		} else if moved {
			log.Printf("[alerts] the CPA connection changed; the next round handles the rest")
			s.signal(true)
			return nil
		}
		if s.settingsGeneration.Load() != generation {
			log.Printf("[alerts] the alert settings changed; the next round sends the rest with them")
			return nil
		}
		if s.held(s.now(), settings) {
			return nil
		}
		msg := RenderTransition(settings.Language, p.Transition, s.now(), s.loc)
		err := notifier.Send(ctx, msg)
		at := s.now()
		if err != nil {
			// Settled before stateMu, which a settings save may hold for its
			// state write: a test send that succeeds meanwhile must find this
			// hold already set, not see it reinstated after its own result.
			s.holdSends(at, err, settings)
		}

		s.stateMu.Lock()
		if err == nil {
			s.engine.MarkSent(p.ID)
			s.lastSend = LastSend{AtMS: at.UnixMilli(), OK: true}
			saveErr := s.persistLocked(ctx)
			s.stateMu.Unlock()
			if saveErr != nil {
				return saveErr
			}
			continue
		}
		text := sendErrorText(err, settings.BotToken)
		s.engine.MarkFailed(p.ID, text)
		s.lastSend = LastSend{AtMS: at.UnixMilli(), Error: text}
		s.stateMu.Unlock()
		log.Printf("[alerts] delivering %s %s failed; retrying on the next tick: %s", p.Transition.Key, p.Transition.Type, text)
		return nil
	}
	return nil
}

// sendTarget is one bot in one chat. Flood control limits each separately.
type sendTarget struct {
	botToken string
	chatID   string
}

func targetOf(settings appmodel.AlertSettings) sendTarget {
	return sendTarget{botToken: settings.BotToken, chatID: settings.ChatID}
}

// sendHold is the latest hold change of one bot and chat: deliveries wait
// until until (zero once a test send succeeded); settledAt is when the
// Telegram result that made the change came back.
type sendHold struct {
	until     time.Time
	settledAt time.Time
}

// sendHolds are the Telegram retry_after waits that a send could not wait
// out, per bot and chat: a wait holds only deliveries with the bot token and
// chat id that got it.
type sendHolds map[sendTarget]sendHold

// holdResultWindow bounds how long after Telegram answered its result may
// still be applied: a send returns within its deadline, which includes the
// RetryAfterAge it reports. Twice the deadline leaves room for the scheduler.
const holdResultWindow = 2 * DefaultTelegramSendDeadline

// holds reports whether deliveries with settings wait at now.
func (h sendHolds) holds(now time.Time, settings appmodel.AlertSettings) bool {
	hold, ok := h[targetOf(settings)]
	return ok && now.Before(hold.until)
}

// settle records the hold change of the Telegram result for target that came
// back at at, unless a later result already settled target: results applied
// out of order (a send waits for the scheduler) keep Telegram's order. Holds
// of other bots and chats that are over by at are dropped once no older
// result of theirs can still be applied (holdResultWindow): dropped earlier,
// a success would let such a result's 429 hold again. Caller holds holdsMu.
func (h *sendHolds) settle(at time.Time, target sendTarget, until time.Time) {
	if hold, ok := (*h)[target]; ok && at.Before(hold.settledAt) {
		return
	}
	for other, hold := range *h {
		if other != target && !at.Before(hold.until) && at.Sub(hold.settledAt) >= holdResultWindow {
			delete(*h, other)
		}
	}
	if *h == nil {
		*h = make(sendHolds, 1)
	}
	(*h)[target] = sendHold{until: until, settledAt: at}
}

// held reports whether a Telegram retry_after holds the deliveries of the
// settings' bot and chat back at now.
func (s *Service) held(now time.Time, settings appmodel.AlertSettings) bool {
	s.holdsMu.Lock()
	defer s.holdsMu.Unlock()
	return s.holds.holds(now, settings)
}

// holdSends holds the alert deliveries of the settings' bot and chat back
// until a Telegram retry_after that the send could not wait out has passed.
// at is when the send returned; the hold is ordered by when Telegram gave
// the 429 (RetryAfterAge earlier when the context cut the wait short), so
// the newest Telegram result of a bot and chat stands, whichever order they
// are applied in: a test that succeeded during a cancelled send's wait is
// not overridden by it.
func (s *Service) holdSends(at time.Time, err error, settings appmodel.AlertSettings) {
	var telegramErr *TelegramError
	if !errors.As(err, &telegramErr) || telegramErr.RetryAfter <= 0 {
		return
	}
	s.holdsMu.Lock()
	defer s.holdsMu.Unlock()
	s.holds.settle(at.Add(-telegramErr.RetryAfterAge), targetOf(settings), at.Add(telegramErr.RetryAfter))
}

// endHold ends the hold of the settings' bot and chat after a send that came
// back at at succeeded, unless a later result holds them again.
func (s *Service) endHold(at time.Time, settings appmodel.AlertSettings) {
	s.holdsMu.Lock()
	defer s.holdsMu.Unlock()
	s.holds.settle(at, targetOf(settings), time.Time{})
}

// syncDetectorStateLocked copies the event-fed detector state, the events
// kept from another CPA and the CPA they belong to into the engine so the
// next persist saves them together. Caller holds stateMu.
func (s *Service) syncDetectorStateLocked() {
	s.detectorMu.Lock()
	downState := s.down.State()
	fallbackState := s.fallback.State()
	baseURL := s.detectorBaseURL
	kept := s.otherCPA.persisted()
	s.detectorMu.Unlock()
	if baseURL != "" {
		// Before any round, the CPA the detectors observed: a restart that
		// resolves another one resets them.
		s.engine.SetCPABaseURL(baseURL)
	}
	if err := s.engine.SetDetectorState(downDetectorName, downState); err != nil {
		log.Printf("[alerts] serialising the down detector state failed: %v", err)
	}
	if err := s.engine.SetDetectorState(fallbackDetectorName, fallbackState); err != nil {
		log.Printf("[alerts] serialising the fallback detector state failed: %v", err)
	}
	if len(kept) == 0 {
		s.engine.ClearDetectorState(otherCPAStateName)
	} else if err := s.engine.SetDetectorState(otherCPAStateName, kept); err != nil {
		log.Printf("[alerts] serialising the events of another CPA failed: %v", err)
	}
}

// persistLocked saves the engine state when it changed. After StopAndWait's
// final write, and while the saved state could not be read, it does nothing.
// Caller holds stateMu.
func (s *Service) persistLocked(ctx context.Context) error {
	if s.closed || !s.stateLoaded || !s.engine.Dirty() {
		return nil
	}
	data, err := json.Marshal(s.engine.Snapshot())
	if err != nil {
		return fmt.Errorf("serialising the alert state: %w", err)
	}
	if err := s.store.SaveAlertState(ctx, data); err != nil {
		log.Printf("[alerts] saving the alert state failed: %v", err)
		return fmt.Errorf("saving the alert state: %w", err)
	}
	s.engine.ClearDirty()
	return nil
}

// observeEvents is observeEventsFrom for events of the CPA the detector
// state belongs to.
func (s *Service) observeEvents(events []usage.Event) bool {
	return s.observeEventsFrom("", events)
}

// observeEventsFrom feeds usage events the collector consumed from the CPA at
// sourceURL ("" when unknown) to the event-based detectors and reports
// whether a fallback episode opened. It never does I/O. While the saved state
// is unread the events are kept for replay instead: nothing is evaluated
// until it is read, and the next tick retries the read. Events of another CPA
// than the detector state's (fromAnotherCPA) are kept instead of observed,
// whether the collector moved ahead of the rounds or a late batch of the old
// CPA came after the switch: a round that switches to their CPA resets the
// detectors and replays them, and the others are dropped by the next round
// (switchBaseURL). Before any round recorded a CPA, the detector state
// belongs to the CPA of the first events observed, so a first round that
// resolves another one resets it.
func (s *Service) observeEventsFrom(sourceURL string, events []usage.Event) bool {
	if len(events) == 0 {
		return false
	}
	source := cpa.NormalizeBaseURL(sourceURL)
	now := s.now()
	s.detectorMu.Lock()
	defer s.detectorMu.Unlock()
	s.intakeSeq++
	var quiet time.Duration
	if s.detectorSettingsKnown {
		quiet = fallbackQuiet(s.detectorSettings)
	}
	if s.preRead != nil {
		s.preRead.add(now, quiet, source, s.intakeSeq, events)
		return false
	}
	if s.detectorBaseURL == "" {
		s.detectorBaseURL = source
	}
	if fromAnotherCPA(source, s.detectorBaseURL) {
		if s.otherCPA == nil {
			s.otherCPA = &preReadBuffer{}
		}
		s.otherCPA.add(now, quiet, source, s.intakeSeq, events)
		return false
	}
	s.down.Observe(events)
	return s.fallback.Observe(now, s.detectorSettings, events)
}

// SendError is a failed delivery of the test message. Message is the
// redacted notifier error: it never carries the token or a response body.
type SendError struct{ Message string }

func (e *SendError) Error() string { return e.Message }

// SendTest sends the test message with the stored token and chat id, also
// while alerts are disabled, and records the outcome as the last send. A
// success ends the retry_after hold of the alert deliveries to the same bot
// and chat; a retry_after it gets holds them. The error never carries the
// token: a *SettingsError when the token or chat id is missing, a *SendError
// when the delivery failed, otherwise a settings storage failure.
func (s *Service) SendTest(ctx context.Context) error {
	settings, err := loadSettings(ctx, s.store)
	if err != nil {
		return err
	}
	switch {
	case strings.TrimSpace(settings.BotToken) == "" && settings.BotTokenUnreadable:
		return settingsError(CodeBotTokenUnreadable, ErrBotTokenUnreadable)
	case strings.TrimSpace(settings.BotToken) == "":
		return settingsError(CodeBotTokenRequired, ErrBotTokenRequired)
	case strings.TrimSpace(settings.ChatID) == "":
		return settingsError(CodeChatIDRequired, ErrChatIDRequired)
	}

	msg := RenderTest(settings.Language, s.now(), s.loc)
	sendErr := s.newNotifier(settings).Send(ctx, msg)
	at := s.now()

	// The hold is settled before stateMu, which a delivery round may hold
	// for its state write: its next message must see the hold.
	if sendErr == nil {
		// A hold of another bot or chat (the settings changed during the
		// test) is not over just because this one answered.
		s.endHold(at, settings)
	} else {
		s.holdSends(at, sendErr, settings)
	}

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	if sendErr == nil {
		s.lastSend = LastSend{AtMS: at.UnixMilli(), OK: true}
		return nil
	}
	text := sendErrorText(sendErr, settings.BotToken)
	s.lastSend = LastSend{AtMS: at.UnixMilli(), Error: text}
	log.Printf("[alerts] the test message failed: %s", text)
	return &SendError{Message: text}
}

// Status returns the firing conditions, the recent history, the latest
// forecast per provider, the poll and send state and the pending count.
func (s *Service) Status() Status {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()

	history := s.engine.History()
	firing := s.engine.Firing()
	status := Status{
		Firing:       make([]StatusFiring, 0, len(firing)),
		History:      make([]StatusHistoryEntry, 0, len(history)),
		PendingCount: s.engine.PendingCount(),
		LastSend:     s.lastSend,
		Forecast: StatusForecasts{
			Claude: StatusForecast{State: ForecastInsufficientData},
			Codex:  StatusForecast{State: ForecastInsufficientData},
		},
	}
	for _, f := range firing {
		status.Firing = append(status.Firing, StatusFiring{
			Key: f.Key, Kind: f.Kind, Severity: f.Severity, FiredAtMS: f.FiredAtMS, Data: f.Data,
		})
	}
	for i := len(history) - 1; i >= 0; i-- {
		h := history[i]
		status.History = append(status.History, StatusHistoryEntry{
			AtMS: h.AtMS, Key: h.Key, Kind: h.Kind, Severity: h.Severity,
			Transition: h.Transition, Sent: h.Sent, SendError: h.SendError,
		})
	}
	for _, result := range s.forecaster.Latest() {
		view := StatusForecast{
			State:                    result.Status,
			EtaMS:                    result.ETAAtMS,
			RemainingWeightedPercent: result.RemainingPercent,
			BurnPerHour:              result.BurnPerHour,
		}
		switch result.Provider {
		case ProviderClaude:
			status.Forecast.Claude = view
		case ProviderCodex:
			status.Forecast.Codex = view
		}
	}
	if last := s.reach.LastSuccess(); !last.IsZero() {
		status.LastPollAtMS = last.UnixMilli()
	}
	switch {
	case s.unconfigured:
		status.LastPollError = errCPANotConfigured
	case s.reach.LastError() != "":
		status.LastPollError = s.reach.LastError()
	default:
		status.LastPollError = s.routingError
	}
	return status
}

// adoptAll marks every kind for silent adoption. Caller holds stateMu.
func (s *Service) adoptAll() {
	s.engine.MarkForAdoption(allKinds...)
}

// active reports whether the settings enable alerts with a usable token and
// chat id.
func active(settings appmodel.AlertSettings) bool {
	return settings.Enabled && strings.TrimSpace(settings.BotToken) != "" && strings.TrimSpace(settings.ChatID) != ""
}

func kindEnabled(settings appmodel.AlertSettings, kind string) bool {
	switch kind {
	case KindDown:
		return settings.Kinds.Down
	case KindCapacity:
		return settings.Kinds.Capacity
	case KindForecast:
		return settings.Kinds.Forecast
	case KindFallback:
		return settings.Kinds.Fallback
	case KindCPAUnreachable:
		return settings.Kinds.CPAUnreachable
	default:
		return false
	}
}

// sendErrorText reduces a notifier error to text that is safe to keep: a
// TelegramError is already redacted; anything else has the token and
// token-shaped strings removed and is bounded.
func sendErrorText(err error, token string) string {
	var telegramErr *TelegramError
	if errors.As(err, &telegramErr) {
		return truncateRunes(telegramErr.Error(), maxSendErrorRunes)
	}
	return truncateRunes(redactDescription(err.Error(), token), maxSendErrorRunes)
}
