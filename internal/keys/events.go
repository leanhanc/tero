package keys

import (
	"context"
	"database/sql"
	"strconv"
	"sync"
	"time"

	"github.com/leanhanc/tero/internal/journal"
)

// EventType names a security event (OWASP ASVS v5.0.0-6.3.4, v5.0.0-16.3.1).
type EventType string

const (
	EventSetupLinkIssued    EventType = "setup_link_issued"
	EventSetupCompleted     EventType = "setup_completed"
	EventSetupCodeFailed    EventType = "setup_code_failed"
	EventLoginSucceeded     EventType = "login_succeeded"
	EventLoginFailed        EventType = "login_failed"
	EventCodeFailed         EventType = "totp_failed"
	EventCodeLocked         EventType = "totp_locked"
	EventLoginReset         EventType = "login_reset"
	EventKeyRotated         EventType = "key_rotated"
	EventCallersRefused     EventType = "callers_refused"
	EventEventsDropped      EventType = "events_dropped"
	EventRateLimited        EventType = "rate_limited"
	EventBreachCheckSkipped EventType = "breach_check_skipped"
	EventBreachReset        EventType = "breach_reset"

	EventPasswordChanged        EventType = "password_changed"
	EventAccountConfirmed       EventType = "account_confirmed"
	EventConfirmFailed          EventType = "confirm_failed"
	EventConfirmCodeFailed      EventType = "confirm_totp_failed"
	EventSessionsEnded          EventType = "sessions_ended"
	EventPasskeyAdded           EventType = "passkey_added"
	EventPasskeyRemoved         EventType = "passkey_removed"
	EventPasskeyLoginSucceeded  EventType = "passkey_login_succeeded"
	EventPasskeyLoginFailed     EventType = "passkey_login_failed"
	EventPasskeyCounterMismatch EventType = "passkey_counter_mismatch"

	EventGitHubConnected           EventType = "github_connected"
	EventGitHubDisconnected        EventType = "github_disconnected"
	EventGitHubInstallationChanged EventType = "github_installation_changed"
	EventWebhookSignatureFailed    EventType = "webhook_signature_failed"

	EventVariablesChanged       EventType = "variables_changed"
	EventVariableSealed         EventType = "variable_sealed"
	EventVariableReplaced       EventType = "variable_replaced"
	EventSourceApproved         EventType = "source_approved"
	EventVariablesRefused       EventType = "variables_release_refused"
	EventSealedVariableReleased EventType = "sealed_variable_released"
	EventRollbackApproved       EventType = "rollback_approved"
	EventRollbackReleased       EventType = "rollback_released"
	EventRollbackRefused        EventType = "rollback_refused"
	EventCopiesDropped          EventType = "release_copies_dropped"

	EventBackupExported EventType = "backup_exported"
	EventBackupRestored EventType = "backup_restored"
)

// Source is who recorded an event. The key service records its own events;
// a caller's events carry the caller, which the caller can't choose.
type Source string

const SourceKeys Source = "tero-keys"

var eventMessages = map[EventType]string{
	EventSetupLinkIssued:    "Dashboard setup link issued",
	EventSetupCompleted:     "Dashboard login set up",
	EventSetupCodeFailed:    "Dashboard setup failed: wrong TOTP code",
	EventLoginSucceeded:     "Dashboard login succeeded",
	EventLoginFailed:        "Dashboard login failed",
	EventCodeFailed:         "Dashboard login with the right password and a wrong TOTP code",
	EventCodeLocked:         "Dashboard login locked for 24 hours after too many wrong TOTP codes",
	EventLoginReset:         "Dashboard login reset on the server",
	EventKeyRotated:         "Master key rotated",
	EventCallersRefused:     "Key service refused connections from unknown processes",
	EventEventsDropped:      "Security events dropped over the per-minute limit",
	EventRateLimited:        "Dashboard logins rate limited",
	EventBreachCheckSkipped: "Online breached-password check unavailable; the bundled list was used",
	EventBreachReset:        "Server reset with sudo tero assume-breach",

	EventPasswordChanged:        "Dashboard password changed",
	EventAccountConfirmed:       "Admin confirmed it's them on a dashboard session",
	EventConfirmFailed:          "Confirmation on a dashboard session failed",
	EventConfirmCodeFailed:      "Confirmation with the right password and a wrong TOTP code",
	EventSessionsEnded:          "Dashboard sessions ended",
	EventPasskeyAdded:           "Passkey added",
	EventPasskeyRemoved:         "Passkey removed",
	EventPasskeyLoginSucceeded:  "Dashboard login with a passkey succeeded",
	EventPasskeyLoginFailed:     "Dashboard login with a passkey failed",
	EventPasskeyCounterMismatch: "Passkey login refused: its signature counter went backwards, so it may have been copied",

	EventGitHubConnected:           "GitHub connected",
	EventGitHubDisconnected:        "GitHub disconnected",
	EventGitHubInstallationChanged: "The GitHub App's installation or its repositories changed",
	EventWebhookSignatureFailed:    "GitHub webhook refused: its signature didn't match",

	EventVariablesChanged:       "App variable changed",
	EventVariableSealed:         "App variable sealed",
	EventVariableReplaced:       "Sealed app variable replaced",
	EventSourceApproved:         "App source approved for its variables",
	EventVariablesRefused:       "App variables refused to a deploy from an unapproved source",
	EventSealedVariableReleased: "Sealed app variable released to the agent",
	EventRollbackApproved:       "Rollback of an app with a sealed variable approved",
	EventRollbackReleased:       "Values a release went live with released to the agent for a rollback",
	EventCopiesDropped:          "Values kept for rollback deleted",
	EventRollbackRefused:        "Values a release went live with refused to a rollback the admin didn't approve",

	EventBackupExported: "Apps' variables exported in a backup with sudo tero backup",
	EventBackupRestored: "Apps' variables restored from a backup with sudo tero restore",
}

// warnings are written to the journal at warning priority.
var warnings = map[EventType]bool{
	EventSetupCodeFailed: true, EventLoginFailed: true, EventCodeFailed: true, EventCodeLocked: true,
	EventLoginReset: true, EventCallersRefused: true, EventEventsDropped: true, EventRateLimited: true,
	EventBreachReset: true, EventConfirmFailed: true, EventConfirmCodeFailed: true, EventPasskeyLoginFailed: true,
	EventPasskeyCounterMismatch: true, EventPasswordChanged: true, EventPasskeyAdded: true, EventPasskeyRemoved: true,
	EventGitHubConnected: true, EventGitHubDisconnected: true, EventWebhookSignatureFailed: true,
	EventVariablesRefused: true, EventSourceApproved: true, EventRollbackApproved: true, EventRollbackRefused: true, EventBackupExported: true, EventBackupRestored: true,
}

// appendable lists the events each caller may append. Everything else is
// recorded by the key service itself, from what it saw happen.
var appendable = map[Caller]map[EventType]bool{
	CallerDashboard: {EventBreachCheckSkipped: true, EventGitHubInstallationChanged: true},
	CallerRoot:      {EventBreachReset: true},
}

// Event is a recorded security event. It never holds a password, TOTP code,
// TOTP secret or token: only what happened, when, from where and who
// recorded it.
type Event struct {
	At     time.Time `json:"at"`
	Type   EventType `json:"type"`
	Source Source    `json:"source"`
	IP     string    `json:"ip,omitempty"`
	Count  int       `json:"count,omitempty"`
	// Subject names what the event concerns, such as an app or a variable.
	// Names are validated before they get here, so they can't forge a line.
	Subject string `json:"subject,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// JournalWriter sends events to the system journal.
type JournalWriter func(priority int, message string, fields map[string]string) error

const (
	// appendLimit is how many events a caller may append per minute.
	appendLimit = 60
	// maxEvents bounds the table: past it, the oldest events anyone can cause
	// from the internet go first (see Prune).
	maxEvents = 100_000
	// loginCheckLimit is how many password and code checks the dashboard
	// may have made per minute, whoever they are for. It bounds how fast a
	// compromised dashboard can guess passwords and fill the log. The login
	// throttle stops other browsers after 10 failures for the account, so an
	// attack from outside can't use it up and lock out the admin's trusted
	// browser.
	loginCheckLimit = 30
	// passkeyCheckLimit is the same bound for passkey answers, counted
	// apart so a flood of junk passkeys from the internet can't use up the
	// password checks. Answers from trusted browsers have a budget of this
	// size of their own, so the flood can't use up the admin's either.
	passkeyCheckLimit = 30
	// eventRetention is how long events are kept.
	eventRetention = 365 * 24 * time.Hour
	// maxIPLength fits any IPv6 address with a zone.
	maxIPLength = 64
)

// record stores an event and writes it to the journal from this unit, whose
// trusted _SYSTEMD_UNIT field marks the genuine copy. A journal failure
// doesn't fail the request: the database copy is the record.
func (s *Service) record(ctx context.Context, event Event) error {
	event = normalizeEvent(event)
	if err := insertEvent(ctx, s.db, event); err != nil {
		return err
	}

	s.writeJournal(event)
	return nil
}

// eventWriter is a database or a transaction.
type eventWriter interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func normalizeEvent(event Event) Event {
	if event.Count == 0 {
		event.Count = 1
	}
	if len(event.IP) > maxIPLength {
		event.IP = event.IP[:maxIPLength]
	}

	return event
}

// insertEvent stores an event as normalizeEvent left it.
func insertEvent(ctx context.Context, db eventWriter, event Event) error {
	_, err := db.ExecContext(ctx,
		"INSERT INTO security_events (at, type, source, ip, count, subject, detail) VALUES (?, ?, ?, ?, ?, ?, ?)",
		event.At.Unix(), string(event.Type), string(event.Source), event.IP, event.Count, event.Subject, event.Detail)
	return err
}

func (s *Service) writeJournal(event Event) {
	if s.journal == nil {
		return
	}

	priority := journal.PriorityInfo
	if warnings[event.Type] {
		priority = journal.PriorityWarning
	}

	fields := map[string]string{"TERO_EVENT": string(event.Type), "TERO_EVENT_SOURCE": string(event.Source)}
	message := eventMessages[event.Type]
	if event.IP != "" {
		fields["TERO_SOURCE_IP"] = event.IP
		message += " from " + event.IP
	}
	if event.Subject != "" {
		fields["TERO_EVENT_SUBJECT"] = event.Subject
		message += ": " + event.Subject
	}
	if event.Detail != "" {
		fields["TERO_EVENT_DETAIL"] = event.Detail
		message += " (" + event.Detail + ")"
	}
	if event.Count > 1 {
		fields["TERO_EVENT_COUNT"] = strconv.Itoa(event.Count)
		message += " (" + strconv.Itoa(event.Count) + " times)"
	}

	s.journal(priority, message, fields)
}

// recordOwn records an event the key service saw itself.
func (s *Service) recordOwn(ctx context.Context, eventType EventType, ip string) error {
	return s.record(ctx, Event{At: s.now(), Type: eventType, Source: SourceKeys, IP: ip})
}

// AppendEvent records an event a caller reports, within its per-minute
// allowance. Past the allowance the event is only counted, and the count is
// recorded as one events_dropped event when the minute ends.
func (s *Service) AppendEvent(ctx context.Context, caller Caller, eventType EventType, ip string) error {
	if !appendable[caller][eventType] {
		return ErrRefused
	}
	if !s.limits.allowAppend(caller, s.now()) {
		return nil
	}

	return s.record(ctx, Event{At: s.now(), Type: eventType, Source: Source(caller), IP: ip})
}

// RecentEvents returns the latest events, newest first.
func (s *Service) RecentEvents(ctx context.Context, limit int) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT at, type, source, ip, count, subject, detail FROM security_events ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		var unix int64
		var event Event
		if err := rows.Scan(&unix, &event.Type, &event.Source, &event.IP, &event.Count, &event.Subject, &event.Detail); err != nil {
			return nil, err
		}
		event.At = time.Unix(unix, 0).UTC()
		events = append(events, event)
	}

	return events, rows.Err()
}

// limits counts appends per caller and refused connections per minute.
type limits struct {
	mu            sync.Mutex
	minute        int64
	appends       map[Caller]int
	checks        int
	passkeyChecks int
	// trustedPasskeyChecks counts passkey answers from trusted browsers.
	trustedPasskeyChecks int
	dropped              int
	refused              int
	// webhookFailures counts webhooks whose signature didn't match.
	webhookFailures int
	// checksRefused counts login checks over loginCheckLimit.
	checksRefused int
}

func (l *limits) roll(now time.Time) {
	minute := now.Unix() / 60
	if minute != l.minute {
		l.minute = minute
		l.appends = map[Caller]int{}
		l.checks = 0
		l.passkeyChecks = 0
		l.trustedPasskeyChecks = 0
	}
}

func (l *limits) allowAppend(caller Caller, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.roll(now)
	l.appends[caller]++
	if l.appends[caller] > appendLimit {
		l.dropped++
		return false
	}

	return true
}

func (l *limits) allowCheck(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.roll(now)
	l.checks++
	if l.checks > loginCheckLimit {
		l.checksRefused++
		return false
	}

	return true
}

func (l *limits) allowPasskeyCheck(now time.Time, isTrustedDevice bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.roll(now)
	checks := &l.passkeyChecks
	if isTrustedDevice {
		checks = &l.trustedPasskeyChecks
	}
	*checks++
	if *checks > passkeyCheckLimit {
		l.checksRefused++
		return false
	}

	return true
}

func (l *limits) countRefused() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refused++
}

func (l *limits) countWebhookFailure() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.webhookFailures++
}

// take returns and resets the dropped, refused, refused-check and webhook
// failure counts.
func (l *limits) take() (dropped, refused, checksRefused, webhookFailures int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	dropped, refused, checksRefused, webhookFailures = l.dropped, l.refused, l.checksRefused, l.webhookFailures
	l.dropped, l.refused, l.checksRefused, l.webhookFailures = 0, 0, 0, 0
	return dropped, refused, checksRefused, webhookFailures
}

// FlushCounts records the dropped events, refused connections, refused
// login checks and refused webhooks counted since the last flush as one event
// each. The server calls it every minute.
func (s *Service) FlushCounts(ctx context.Context) error {
	dropped, refused, checksRefused, webhookFailures := s.limits.take()
	for _, count := range []struct {
		eventType EventType
		count     int
	}{
		{EventEventsDropped, dropped},
		{EventCallersRefused, refused},
		{EventRateLimited, checksRefused},
		{EventWebhookSignatureFailed, webhookFailures},
	} {
		if count.count == 0 {
			continue
		}
		event := Event{At: s.now(), Type: count.eventType, Source: SourceKeys, Count: count.count}
		if err := s.record(ctx, event); err != nil {
			return err
		}
	}

	return nil
}
