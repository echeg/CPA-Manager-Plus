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

// Status is the public alerting status. It never carries a secret: labels,
// keys and allowlisted error texts only.
type Status struct {
	Firing []FiringCondition `json:"firing"`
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
//   - tickMu serialises ticks; the engine, the forecaster and persistence are
//     only changed under it.
//   - stateMu guards the engine, the forecaster, the reachability tracker and
//     the status fields. It is released around CPA and notifier I/O so Status
//     never waits on the network.
//   - detectorMu guards the event-fed detectors (down, fallback) and the
//     settings copy they use. Lock order: stateMu before detectorMu.
//   - runMu guards the Run lifecycle fields.
type Service struct {
	store       Store
	resolver    SetupResolver
	cpa         *CPAClient
	newNotifier NotifierFactory
	now         func() time.Time
	// loc is the zone of the times in messages; nil means the server zone.
	loc *time.Location

	// settingsMu serialises the load-merge-save of a settings change.
	settingsMu sync.Mutex
	tickMu     sync.Mutex

	stateMu    sync.Mutex
	engine     *Engine
	forecaster *Forecaster
	reach      CPAReachability
	// adopt holds the kinds whose next valid evaluation is adopted silently:
	// all of them on a start without saved state and after enabling, and a
	// kind whose toggle is off.
	adopt map[string]bool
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

	detectorMu sync.Mutex
	down       *DownDetector
	fallback   *FallbackDetector
	// detectorSettings is the copy of the settings the event-fed detectors
	// use between ticks; it is refreshed by every enabled tick.
	detectorSettings appmodel.AlertSettings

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
		adopt:            make(map[string]bool, len(allKinds)),
		down:             NewDownDetector(DownState{}),
		fallback:         NewFallbackDetector(FallbackState{}),
		detectorSettings: defaultSettings(),
		wake:             make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
	}
}

// restore loads the engine and detector state and the settings. Without a
// readable saved state every kind is adopted silently on its first valid
// evaluation, so conditions that are already true are not announced.
func (s *Service) restore() {
	ctx, cancel := context.WithTimeout(context.Background(), stateLoadTimeout)
	defer cancel()

	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	s.detectorMu.Lock()
	defer s.detectorMu.Unlock()

	restored := false
	raw, err := s.store.LoadAlertState(ctx)
	switch {
	case err != nil:
		log.Printf("[alerts] loading the alert state failed; starting without it: %v", err)
	case len(raw) > 0:
		var state State
		if err := json.Unmarshal(raw, &state); err != nil {
			log.Printf("[alerts] the stored alert state is unreadable; starting without it")
			break
		}
		engine := NewEngine(state)
		var downState DownState
		if err := engine.DetectorState(downDetectorName, &downState); err != nil {
			log.Printf("[alerts] the stored down detector state is unreadable; it starts empty")
			downState = DownState{}
		}
		var fallbackState FallbackState
		if err := engine.DetectorState(fallbackDetectorName, &fallbackState); err != nil {
			log.Printf("[alerts] the stored fallback detector state is unreadable; it starts empty")
			fallbackState = FallbackState{}
		}
		s.engine = engine
		s.down = NewDownDetector(downState)
		s.fallback = NewFallbackDetector(fallbackState)
		restored = true
	}
	if !restored {
		s.adoptAll()
	}

	// A process that starts with alerts enabled continues where the saved
	// state left off; one that starts disabled adopts on enabling.
	settings, err := loadSettings(ctx, s.store)
	if err != nil {
		log.Printf("[alerts] loading the alert settings at start failed: %v", err)
		s.enabledLastTick = true
		return
	}
	s.enabledLastTick = active(settings)
	s.detectorSettings = settings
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
// ErrSettingsChanged. The next tick picks the change up.
func (s *Service) SaveSettings(ctx context.Context, in SettingsInput) (SettingsView, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	saved, err := saveSettings(ctx, s.store, in)
	if err != nil {
		return SettingsView{}, err
	}
	return viewSettings(saved), nil
}

// Tick runs one evaluation round:
//  1. load the settings; stop when alerts are disabled or unconfigured;
//  2. resolve the CPA connection; a changed base URL clears every cache;
//  3. poll the credentials and the routing profiles;
//  4. record the forecast samples;
//  5. build the conditions per kind;
//  6. apply the kinds whose data is valid and whose toggle is on (adopting
//     silently where a kind is due for adoption);
//  7. persist, then send the pending transitions oldest first;
//  8. persist the state when it changed.
//
// The returned error is a settings, resolver or persistence failure; CPA
// poll and send failures are recorded in the status instead.
func (s *Service) Tick(ctx context.Context) error {
	return s.tick(ctx, true)
}

// tick is Tick; with poll false the round evaluates the event-fed kinds
// from the cached data without a new CPA poll.
func (s *Service) tick(ctx context.Context, poll bool) error {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()

	settings, err := loadSettings(ctx, s.store)
	if err != nil {
		return err
	}
	if !active(settings) {
		s.stateMu.Lock()
		s.enabledLastTick = false
		s.stateMu.Unlock()
		return nil
	}
	s.detectorMu.Lock()
	s.detectorSettings = settings
	s.detectorMu.Unlock()

	setup, ok, err := s.resolver.ResolveSetup(ctx)
	if err != nil {
		return fmt.Errorf("resolving the CPA connection: %w", err)
	}
	baseURL := cpa.NormalizeBaseURL(setup.CPAUpstreamURL)
	managementKey := strings.TrimSpace(setup.ManagementKey)
	if !ok || baseURL == "" || managementKey == "" {
		s.stateMu.Lock()
		s.unconfigured = true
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
		s.adoptAll()
		if n := s.engine.SupersedePending(); n > 0 {
			log.Printf("[alerts] dropped %d undelivered alert(s) queued before alerts were turned off", n)
		}
		s.enabledLastTick = true
	}
	s.switchBaseURL(baseURL)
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
	s.evaluate(now, settings, credentials, poll && credErr == nil)
	saveErr := s.persistLocked(ctx)
	s.stateMu.Unlock()

	s.deliver(ctx, settings)

	s.stateMu.Lock()
	if err := s.persistLocked(ctx); err != nil && saveErr == nil {
		saveErr = err
	}
	s.stateMu.Unlock()
	return saveErr
}

// switchBaseURL records the CPA base URL the state belongs to. When it
// changed, routing, samples and detector caches are dropped and every kind is
// adopted silently on its next valid evaluation: conditions of the old CPA
// must neither resolve nor carry over as messages. Caller holds stateMu.
func (s *Service) switchBaseURL(baseURL string) {
	previous := s.engine.CPABaseURL()
	if previous == baseURL {
		return
	}
	if previous != "" {
		log.Printf("[alerts] the CPA connection changed; alert caches were cleared")
		s.detectorMu.Lock()
		s.down.Reset()
		s.fallback.Reset()
		s.detectorMu.Unlock()
		s.forecaster.Reset()
		s.reach = CPAReachability{}
		s.routingError = ""
		s.adoptAll()
	}
	s.engine.SetCPABaseURL(baseURL)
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
	s.down.Prune(credentials)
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
		valid: s.adopt[KindCPAUnreachable] || len(reachConditions) > 0 ||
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
			// A kind that is off forgets its firing keys without a message
			// and adopts silently once it is back on.
			s.engine.AdoptSilently(now, kind, nil)
			s.adopt[kind] = true
			continue
		}
		result := results[kind]
		if !result.valid {
			continue
		}
		if s.adopt[kind] {
			s.engine.AdoptSilently(now, kind, result.conditions)
			delete(s.adopt, kind)
			continue
		}
		s.engine.Apply(now, kind, result.conditions)
	}
}

// deliver sends the pending transitions oldest first. Every pending entry was
// persisted before this round. A failed send stops the round: the rest keep
// their order and are retried on the next tick. ExpirePending gives up on a
// transition once it is 24 h old.
func (s *Service) deliver(ctx context.Context, settings appmodel.AlertSettings) {
	s.stateMu.Lock()
	for _, expired := range s.engine.ExpirePending(s.now()) {
		log.Printf("[alerts] gave up delivering %s %s after 24 h", expired.Transition.Key, expired.Transition.Type)
	}
	pending := s.engine.Pending()
	s.stateMu.Unlock()
	if len(pending) == 0 {
		return
	}

	notifier := s.newNotifier(settings)
	for _, p := range pending {
		msg := RenderTransition(settings.Language, p.Transition, s.now(), s.loc)
		err := notifier.Send(ctx, msg)
		at := s.now()

		s.stateMu.Lock()
		if err == nil {
			s.engine.MarkSent(p.ID)
			s.lastSend = LastSend{AtMS: at.UnixMilli(), OK: true}
			s.stateMu.Unlock()
			continue
		}
		text := sendErrorText(err, settings.BotToken)
		s.engine.MarkFailed(p.ID, text)
		s.lastSend = LastSend{AtMS: at.UnixMilli(), Error: text}
		s.stateMu.Unlock()
		log.Printf("[alerts] delivering %s %s failed; retrying on the next tick: %s", p.Transition.Key, p.Transition.Type, text)
		return
	}
}

// syncDetectorStateLocked copies the event-fed detector state into the
// engine so the next persist saves it. Caller holds stateMu.
func (s *Service) syncDetectorStateLocked() {
	s.detectorMu.Lock()
	downState := s.down.State()
	fallbackState := s.fallback.State()
	s.detectorMu.Unlock()
	if err := s.engine.SetDetectorState(downDetectorName, downState); err != nil {
		log.Printf("[alerts] serialising the down detector state failed: %v", err)
	}
	if err := s.engine.SetDetectorState(fallbackDetectorName, fallbackState); err != nil {
		log.Printf("[alerts] serialising the fallback detector state failed: %v", err)
	}
}

// persistLocked saves the engine state when it changed. After StopAndWait's
// final write it does nothing. Caller holds stateMu.
func (s *Service) persistLocked(ctx context.Context) error {
	if s.closed || !s.engine.Dirty() {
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

// observeEvents feeds usage events to the event-based detectors and reports
// whether a fallback episode opened. It never does I/O.
func (s *Service) observeEvents(events []usage.Event) bool {
	if len(events) == 0 {
		return false
	}
	now := s.now()
	s.detectorMu.Lock()
	defer s.detectorMu.Unlock()
	s.down.Observe(events)
	return s.fallback.Observe(now, s.detectorSettings, events)
}

// SendError is a failed delivery of the test message. Message is the
// redacted notifier error: it never carries the token or a response body.
type SendError struct{ Message string }

func (e *SendError) Error() string { return e.Message }

// SendTest sends the test message with the stored token and chat id, also
// while alerts are disabled, and records the outcome as the last send. The
// error never carries the token: a *SettingsError when the token or chat id
// is missing, a *SendError when the delivery failed, otherwise a settings
// storage failure.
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
	status := Status{
		Firing:       s.engine.Firing(),
		History:      make([]StatusHistoryEntry, 0, len(history)),
		PendingCount: s.engine.PendingCount(),
		LastSend:     s.lastSend,
		Forecast: StatusForecasts{
			Claude: StatusForecast{State: ForecastInsufficientData},
			Codex:  StatusForecast{State: ForecastInsufficientData},
		},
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
	for _, kind := range allKinds {
		s.adopt[kind] = true
	}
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
