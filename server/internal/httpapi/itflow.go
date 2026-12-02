package httpapi

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Fenron-dev/Quest-Log/server/internal/itflow"
	"github.com/Fenron-dev/Quest-Log/server/internal/itflowsync"
	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

// ITFlow is the ITFlow part of the server (itflowsync.Service).
type ITFlow interface {
	Status(ctx context.Context) (itflowsync.Status, error)
	Clients(ctx context.Context) ([]store.ITFlowClient, error)
	Tickets(ctx context.Context, f store.TicketFilter) ([]store.ITFlowTicket, error)
	RequestSync() bool
	BookTime(ctx context.Context, req itflowsync.BookingRequest) (itflowsync.BookingResult, error)
}

func (s *server) routeITFlow(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/itflow/status", s.requireAuth(s.itflowStatus))
	mux.Handle("GET /api/v1/itflow/clients", s.requireAuth(s.needITFlow(s.itflowClients)))
	mux.Handle("GET /api/v1/itflow/tickets", s.requireAuth(s.needITFlow(s.itflowTickets)))
	mux.Handle("POST /api/v1/itflow/sync", s.requireAuth(s.needITFlow(s.itflowSync)))
	mux.Handle("POST /api/v1/itflow/tickets/{id}/time", s.requireAuth(s.needITFlow(s.itflowBookTime)))
}

func (s *server) needITFlow(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.itflow == nil {
			writeError(w, http.StatusServiceUnavailable, "itflow_not_configured")
			return
		}
		next(w, r)
	}
}

type itflowStatusResponse struct {
	Configured  bool       `json:"configured"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	LastAttempt *time.Time `json:"last_attempt,omitempty"`
	Problem     string     `json:"problem,omitempty"`
	Syncing     bool       `json:"syncing"`
	Clients     int        `json:"clients"`
	Tickets     int        `json:"tickets"`
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func (s *server) itflowStatus(w http.ResponseWriter, r *http.Request) {
	if s.itflow == nil {
		writeJSON(w, http.StatusOK, itflowStatusResponse{})
		return
	}
	st, err := s.itflow.Status(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, itflowStatusResponse{
		Configured:  true,
		LastSuccess: timePtr(st.LastSuccess),
		LastAttempt: timePtr(st.LastAttempt),
		Problem:     st.Problem,
		Syncing:     st.Running,
		Clients:     st.Clients,
		Tickets:     st.Tickets,
	})
}

type clientJSON struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Abbreviation string `json:"abbreviation"`
	Lead         bool   `json:"lead"`
	Archived     bool   `json:"archived"`
}

func (s *server) itflowClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.itflow.Clients(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]clientJSON, 0, len(clients))
	for _, c := range clients {
		out = append(out, clientJSON(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": out})
}

type ticketJSON struct {
	ID         int64  `json:"id"`
	ClientID   *int64 `json:"client_id"`
	Number     string `json:"number"`
	Subject    string `json:"subject"`
	Status     int64  `json:"status"`
	StatusName string `json:"status_name"`
	Priority   string `json:"priority"`
	Billable   bool   `json:"billable"`
	ProjectID  *int64 `json:"project_id"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	ResolvedAt string `json:"resolved_at"`
	ClosedAt   string `json:"closed_at"`
	Archived   bool   `json:"archived"`
	Open       bool   `json:"open"`
}

func idPtr(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	return &id
}

func (s *server) itflowTickets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var f store.TicketFilter
	if raw := q.Get("client_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request")
			return
		}
		f.ClientID = id
	}
	switch q.Get("include_closed") {
	case "", "0", "false":
	case "1", "true":
		f.IncludeClosed = true
	default:
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	tickets, err := s.itflow.Tickets(r.Context(), f)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]ticketJSON, 0, len(tickets))
	for _, t := range tickets {
		out = append(out, ticketJSON{
			ID: t.ID, ClientID: idPtr(t.ClientID), Number: t.Number, Subject: t.Subject,
			Status: t.Status, StatusName: t.StatusName, Priority: t.Priority, Billable: t.Billable,
			ProjectID: idPtr(t.ProjectID), CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
			ResolvedAt: t.ResolvedAt, ClosedAt: t.ClosedAt, Archived: t.Archived, Open: t.Open(),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tickets": out})
}

func (s *server) itflowSync(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": s.itflow.RequestSync()})
}

type bookTimeRequest struct {
	BookingID string `json:"booking_id"`
	Minutes   int    `json:"minutes"`
	Note      string `json:"note"`
}

type bookTimeResponse struct {
	ReplyID  int64 `json:"reply_id"`
	Replayed bool  `json:"replayed"`
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

const (
	maxBookingMinutes = 24 * 60
	maxNoteChars      = 4000
)

func (s *server) itflowBookTime(w http.ResponseWriter, r *http.Request) {
	ticketID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || ticketID <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	var req bookTimeRequest
	if !decode(w, r, &req) {
		return
	}
	note := strings.TrimSpace(req.Note)
	if !uuidPattern.MatchString(req.BookingID) || req.Minutes < 1 || req.Minutes > maxBookingMinutes ||
		note == "" || utf8.RuneCountInString(note) > maxNoteChars {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	res, err := s.itflow.BookTime(r.Context(), itflowsync.BookingRequest{
		ID:       strings.ToLower(req.BookingID),
		UserID:   identity(r).UserID,
		TicketID: ticketID,
		Minutes:  req.Minutes,
		Note:     note,
	})
	if err != nil {
		s.bookingError(w, r, err)
		return
	}
	status := http.StatusCreated
	if res.Replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, bookTimeResponse{ReplyID: res.ReplyID, Replayed: res.Replayed})
}

// bookingError maps booking failures to stable codes for the app.
func (s *server) bookingError(w http.ResponseWriter, r *http.Request, err error) {
	var rejected *itflow.RejectedError
	switch {
	case errors.Is(err, itflowsync.ErrTicketUnknown):
		writeError(w, http.StatusNotFound, "ticket_unknown")
	case errors.Is(err, itflowsync.ErrTicketClosed):
		writeError(w, http.StatusConflict, "ticket_closed")
	case errors.Is(err, itflowsync.ErrBookingConflict):
		writeError(w, http.StatusConflict, "booking_conflict")
	case errors.Is(err, itflowsync.ErrBookingPending):
		writeError(w, http.StatusConflict, "booking_pending")
	case errors.As(err, &rejected):
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Code: "itflow_rejected", Message: rejected.Reason})
	case errors.Is(err, itflow.ErrUnauthorized):
		writeError(w, http.StatusBadGateway, "itflow_unauthorized")
	case errors.Is(err, itflow.ErrForbidden):
		writeError(w, http.StatusBadGateway, "itflow_forbidden")
	case errors.Is(err, itflow.ErrNotFound):
		writeError(w, http.StatusBadGateway, "itflow_outdated")
	case errors.Is(err, itflowsync.ErrOutcomeUnknown):
		writeError(w, http.StatusGatewayTimeout, "booking_unknown")
	default:
		s.internalError(w, r, err)
	}
}
