// Package itflowsync keeps a copy of the ITFlow clients and tickets in the
// server database and books time on ITFlow tickets for the app.
package itflowsync

import (
	"context"
	"errors"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/itflow"
	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

// API is the part of the ITFlow client the service uses.
type API interface {
	ReadAll(ctx context.Context, module string) ([]itflow.Row, error)
	CreateTicketReply(ctx context.Context, r itflow.TicketReply) (int64, error)
}

// Mirror is the part of the database the service uses.
type Mirror interface {
	ReplaceITFlowClients(ctx context.Context, rows []store.ITFlowClient, now time.Time) error
	ReplaceITFlowTickets(ctx context.Context, rows []store.ITFlowTicket, now time.Time) error
	ITFlowCounts(ctx context.Context) (clients, tickets int, err error)
	ITFlowClients(ctx context.Context) ([]store.ITFlowClient, error)
	ITFlowTickets(ctx context.Context, f store.TicketFilter) ([]store.ITFlowTicket, error)
	ITFlowTicket(ctx context.Context, id int64) (store.ITFlowTicket, error)
	ClaimBooking(ctx context.Context, b store.Booking, now time.Time) (store.Booking, bool, error)
	FinishBooking(ctx context.Context, id string, replyID int64, now time.Time) error
	FailBooking(ctx context.Context, id string, now time.Time) error
}

// Sync problems, reported to the app as stable codes.
const (
	ProblemUnauthorized = "unauthorized" // key rejected or expired
	ProblemForbidden    = "forbidden"    // key lacks a permission
	ProblemOutdated     = "outdated"     // endpoint missing: ITFlow too old
	ProblemEmpty        = "empty_result" // ITFlow suddenly returned nothing
	ProblemUnreachable  = "unreachable"  // network, timeout or server error
	ProblemDatabase     = "database"     // our own database failed
)

const (
	syncCooldown   = time.Minute // minimum gap for requested syncs
	bookingTimeout = 30 * time.Second
)

var errEmpty = errors.New("itflowsync: ITFlow returned no records although some are stored")

// Status describes the last synchronisation.
type Status struct {
	LastSuccess time.Time
	LastAttempt time.Time
	Problem     string // empty when the last attempt worked
	Running     bool
	Clients     int
	Tickets     int
}

// Service synchronises in the background and books time.
type Service struct {
	api      API
	mirror   Mirror
	log      *slog.Logger
	interval time.Duration
	now      func() time.Time
	trigger  chan struct{}

	mu     sync.Mutex
	status Status
}

// New returns a service. now may be nil (time.Now).
func New(api API, mirror Mirror, log *slog.Logger, interval time.Duration, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{api: api, mirror: mirror, log: log, interval: interval, now: now, trigger: make(chan struct{}, 1)}
}

// Run synchronises now and then every interval, or earlier on request,
// until ctx ends.
func (s *Service) Run(ctx context.Context) {
	for {
		_ = s.SyncOnce(ctx)
		t := time.NewTimer(s.interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.trigger:
			t.Stop()
		}
	}
}

// RequestSync asks Run for an early sync. It returns false if a sync started
// less than a minute ago or is running.
func (s *Service) RequestSync() bool {
	s.mu.Lock()
	busy := s.status.Running || (!s.status.LastAttempt.IsZero() && s.now().Sub(s.status.LastAttempt) < syncCooldown)
	s.mu.Unlock()
	if busy {
		return false
	}
	select {
	case s.trigger <- struct{}{}:
	default:
	}
	return true
}

// Status returns the state of the last sync and the stored counts.
func (s *Service) Status(ctx context.Context) (Status, error) {
	s.mu.Lock()
	st := s.status
	s.mu.Unlock()
	c, t, err := s.mirror.ITFlowCounts(ctx)
	st.Clients, st.Tickets = c, t
	return st, err
}

// Clients returns the stored ITFlow clients.
func (s *Service) Clients(ctx context.Context) ([]store.ITFlowClient, error) {
	return s.mirror.ITFlowClients(ctx)
}

// Tickets returns stored ITFlow tickets.
func (s *Service) Tickets(ctx context.Context, f store.TicketFilter) ([]store.ITFlowTicket, error) {
	return s.mirror.ITFlowTickets(ctx, f)
}

// SyncOnce reads all clients and tickets from ITFlow and replaces the
// stored copy. Nothing is replaced unless both reads succeed.
func (s *Service) SyncOnce(ctx context.Context) error {
	start := s.now()
	s.mu.Lock()
	s.status.Running = true
	s.status.LastAttempt = start
	s.mu.Unlock()

	err := s.sync(ctx, start)

	s.mu.Lock()
	s.status.Running = false
	if err == nil {
		s.status.LastSuccess = start
		s.status.Problem = ""
	} else {
		s.status.Problem = problem(err)
	}
	s.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		s.log.Warn("itflow sync failed", "problem", problem(err), "err", err)
	} else if err == nil {
		s.log.Info("itflow sync done", "ms", s.now().Sub(start).Milliseconds())
	}
	return err
}

func (s *Service) sync(ctx context.Context, now time.Time) error {
	clientRows, err := s.api.ReadAll(ctx, "clients")
	if err != nil {
		return err
	}
	ticketRows, err := s.api.ReadAll(ctx, "tickets")
	if err != nil {
		return err
	}
	clients, tickets := MapClients(clientRows), MapTickets(ticketRows)

	// ITFlow also answers "no records" when its own query fails. An empty
	// answer must not wipe a filled copy.
	if len(clients) == 0 || len(tickets) == 0 {
		storedClients, storedTickets, err := s.mirror.ITFlowCounts(ctx)
		if err != nil {
			return dbError{err}
		}
		if (len(clients) == 0 && storedClients > 0) || (len(tickets) == 0 && storedTickets > 0) {
			return errEmpty
		}
	}
	if err := s.mirror.ReplaceITFlowClients(ctx, clients, now); err != nil {
		return dbError{err}
	}
	if err := s.mirror.ReplaceITFlowTickets(ctx, tickets, now); err != nil {
		return dbError{err}
	}
	return nil
}

type dbError struct{ error }

func (e dbError) Unwrap() error { return e.error }

func problem(err error) string {
	var db dbError
	switch {
	case errors.As(err, &db):
		return ProblemDatabase
	case errors.Is(err, itflow.ErrUnauthorized):
		return ProblemUnauthorized
	case errors.Is(err, itflow.ErrForbidden):
		return ProblemForbidden
	case errors.Is(err, itflow.ErrNotFound):
		return ProblemOutdated
	case errors.Is(err, errEmpty):
		return ProblemEmpty
	}
	return ProblemUnreachable
}

// MapClients turns ITFlow rows into stored clients, skipping rows without
// an ID and duplicates (paging can repeat a row when data changes).
func MapClients(rows []itflow.Row) []store.ITFlowClient {
	out := make([]store.ITFlowClient, 0, len(rows))
	seen := map[int64]bool{}
	for _, r := range rows {
		id := r.Int("client_id")
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, store.ITFlowClient{
			ID:           id,
			Name:         strings.TrimSpace(r.String("client_name")),
			Abbreviation: strings.TrimSpace(r.String("client_abbreviation")),
			Lead:         r.Bool("client_lead"),
			Archived:     r.Set("client_archived_at"),
		})
	}
	return out
}

var statusNames = map[int64]string{
	store.TicketStatusNew:      "New",
	store.TicketStatusOpen:     "Open",
	store.TicketStatusOnHold:   "On Hold",
	store.TicketStatusResolved: "Resolved",
	store.TicketStatusClosed:   "Closed",
}

// MapTickets turns ITFlow rows into stored tickets.
func MapTickets(rows []itflow.Row) []store.ITFlowTicket {
	out := make([]store.ITFlowTicket, 0, len(rows))
	seen := map[int64]bool{}
	for _, r := range rows {
		id := r.Int("ticket_id")
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		status, name := ticketStatus(r)
		t := store.ITFlowTicket{
			ID:         id,
			ClientID:   r.Int("ticket_client_id"),
			Number:     r.String("ticket_prefix") + r.String("ticket_number"),
			Subject:    strings.TrimSpace(r.String("ticket_subject")),
			Status:     status,
			StatusName: name,
			Priority:   r.String("ticket_priority"),
			Billable:   r.Bool("ticket_billable"),
			ProjectID:  r.Int("ticket_project_id"),
			CreatedAt:  dateValue(r, "ticket_created_at"),
			UpdatedAt:  dateValue(r, "ticket_updated_at"),
			ResolvedAt: dateValue(r, "ticket_resolved_at"),
			ClosedAt:   dateValue(r, "ticket_closed_at"),
			Archived:   r.Set("ticket_archived_at"),
		}
		out = append(out, t)
	}
	return out
}

// ticketStatus reads the status: an ID in current ITFlow versions, a name in
// old ones.
func ticketStatus(r itflow.Row) (int64, string) {
	if id := r.Int("ticket_status"); id > 0 {
		if name := strings.TrimSpace(r.String("ticket_status_name")); name != "" {
			return id, name
		}
		if name, ok := statusNames[id]; ok {
			return id, name
		}
		return id, "Status " + strconv.FormatInt(id, 10)
	}
	name := strings.TrimSpace(r.String("ticket_status"))
	for id, n := range statusNames {
		if strings.EqualFold(n, name) {
			return id, n
		}
	}
	if name == "" {
		name = "?"
	}
	return 0, name
}

func dateValue(r itflow.Row, key string) string {
	if !r.Set(key) {
		return ""
	}
	return strings.TrimSpace(r.String(key))
}

// Booking errors.
var (
	// ErrTicketUnknown means the ticket is not in the stored copy.
	ErrTicketUnknown = errors.New("itflowsync: ticket unknown")
	// ErrTicketClosed means the ticket takes no more time.
	ErrTicketClosed = errors.New("itflowsync: ticket closed")
	// ErrBookingConflict means the booking ID was used for something else.
	ErrBookingConflict = errors.New("itflowsync: booking id already used")
	// ErrBookingPending means an earlier attempt with this ID has no known
	// outcome; someone has to check ITFlow.
	ErrBookingPending = errors.New("itflowsync: earlier attempt unresolved")
	// ErrOutcomeUnknown means ITFlow may or may not have stored the time.
	ErrOutcomeUnknown = errors.New("itflowsync: outcome unknown")
)

// BookingRequest is time to put on a ticket.
type BookingRequest struct {
	ID       string // UUID chosen by the app; repeating it never books twice
	UserID   string
	TicketID int64
	Minutes  int
	Note     string
}

// BookingResult is the stored reply.
type BookingResult struct {
	ReplyID  int64
	Replayed bool // true when the booking had already been done earlier
}

// BookTime writes an internal reply with the time onto the ticket.
func (s *Service) BookTime(ctx context.Context, req BookingRequest) (BookingResult, error) {
	ticket, err := s.mirror.ITFlowTicket(ctx, req.TicketID)
	if errors.Is(err, store.ErrNotFound) {
		return BookingResult{}, ErrTicketUnknown
	}
	if err != nil {
		return BookingResult{}, err
	}

	// Finish what was started even if the app hangs up meanwhile, so the
	// outcome is known.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookingTimeout)
	defer cancel()

	want := store.Booking{ID: req.ID, UserID: req.UserID, TicketID: req.TicketID, Seconds: int64(req.Minutes) * 60}
	got, claimed, err := s.mirror.ClaimBooking(ctx, want, s.now())
	if err != nil {
		return BookingResult{}, err
	}
	if !claimed {
		if got.UserID != want.UserID || got.TicketID != want.TicketID || got.Seconds != want.Seconds {
			return BookingResult{}, ErrBookingConflict
		}
		switch got.State {
		case store.BookingDone:
			return BookingResult{ReplyID: got.ReplyID, Replayed: true}, nil
		case store.BookingPending:
			return BookingResult{}, ErrBookingPending
		}
		return BookingResult{}, ErrBookingConflict
	}

	if !ticket.Open() {
		_ = s.mirror.FailBooking(ctx, req.ID, s.now())
		return BookingResult{}, ErrTicketClosed
	}

	replyID, err := s.api.CreateTicketReply(ctx, itflow.TicketReply{
		TicketID:   ticket.ID,
		ClientID:   ticket.ClientID,
		HTML:       NoteHTML(req.Note),
		TimeWorked: time.Duration(req.Minutes) * time.Minute,
	})
	if err != nil {
		if definite(err) {
			if ferr := s.mirror.FailBooking(ctx, req.ID, s.now()); ferr != nil {
				s.log.Error("marking booking failed", "err", ferr)
			}
			return BookingResult{}, err
		}
		s.log.Warn("itflow booking outcome unknown", "err", err)
		return BookingResult{}, errors.Join(ErrOutcomeUnknown, err)
	}
	if err := s.mirror.FinishBooking(ctx, req.ID, replyID, s.now()); err != nil {
		// ITFlow has the time; only our note of it is missing. A retry would
		// find the booking pending and ask for a check instead of booking
		// twice.
		s.log.Error("storing finished booking", "err", err)
	}
	return BookingResult{ReplyID: replyID}, nil
}

// definite reports whether ITFlow certainly did not store the reply.
func definite(err error) bool {
	return errors.Is(err, itflow.ErrRejected) || errors.Is(err, itflow.ErrUnauthorized) ||
		errors.Is(err, itflow.ErrForbidden) || errors.Is(err, itflow.ErrNotFound)
}

// NoteHTML turns the app's plain text into the HTML ITFlow expects.
func NoteHTML(note string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(note), "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = html.EscapeString(l)
	}
	return strings.Join(lines, "<br>\n")
}
