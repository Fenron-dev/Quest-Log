package itflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// ErrRejected means ITFlow refused a write, e.g. because the ticket is
// closed. A *RejectedError carries ITFlow's reason when it gave one.
var ErrRejected = errors.New("itflow: request rejected")

// RejectedError is ErrRejected with ITFlow's reason.
type RejectedError struct {
	// Reason is ITFlow's message, cleaned up for display; may be empty.
	Reason string
}

func (e *RejectedError) Error() string {
	if e.Reason == "" {
		return ErrRejected.Error()
	}
	return ErrRejected.Error() + ": " + e.Reason
}

// Is makes errors.Is(err, ErrRejected) work.
func (e *RejectedError) Is(target error) bool { return target == ErrRejected }

const (
	// PageSize is how many records one read asks for.
	PageSize = 200
	// maxPages stops a runaway paging loop.
	maxPages = 1000
)

// ReadAll pages through <module>/read and returns every record. ITFlow
// answers "success: False" once there is nothing (more) to read.
func (c *Client) ReadAll(ctx context.Context, module string) ([]Row, error) {
	var all []Row
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("itflow: %s has more than %d pages", module, maxPages)
		}
		res, err := c.Read(ctx, module, url.Values{
			"limit":  {strconv.Itoa(PageSize)},
			"offset": {strconv.Itoa(page * PageSize)},
		})
		if err != nil {
			return nil, err
		}
		if !res.Success {
			break
		}
		for _, d := range res.Data {
			all = append(all, Row(d))
		}
		if len(res.Data) < PageSize {
			break
		}
	}
	return all, nil
}

// TicketReply is an internal note on a ticket, optionally with time.
type TicketReply struct {
	TicketID int64
	// ClientID is the ticket's client; keys limited to some clients need it.
	// 0 leaves it out.
	ClientID int64
	// HTML is the note; ITFlow treats it as HTML, so escape plain text.
	HTML       string
	TimeWorked time.Duration
}

// CreateTicketReply adds an internal reply and returns its ID. The reply is
// always internal: a public reply would email the client.
func (c *Client) CreateTicketReply(ctx context.Context, r TicketReply) (int64, error) {
	if r.TicketID <= 0 || strings.TrimSpace(r.HTML) == "" {
		return 0, errors.New("itflow: ticket and text are required")
	}
	if r.TimeWorked < 0 || r.TimeWorked >= 1000*time.Hour {
		return 0, errors.New("itflow: time worked out of range")
	}
	fields := map[string]any{
		"ticket_id":                r.TicketID,
		"ticket_reply":             r.HTML,
		"ticket_reply_type":        "Internal",
		"ticket_reply_time_worked": FormatTimeWorked(r.TimeWorked),
	}
	if r.ClientID > 0 {
		fields["client_id"] = r.ClientID
	}
	res, err := c.send(ctx, http.MethodPost, "ticket_replies", "create", nil, fields)
	if err != nil {
		return 0, err
	}
	if res.Status == http.StatusBadRequest {
		return 0, &RejectedError{Reason: cleanReason(res.Message)}
	}
	if err := statusError(res.Status); err != nil {
		return 0, err
	}
	if !res.Success || len(res.Data) == 0 {
		// ITFlow's text here is a generic technical hint; the usual cause is
		// a ticket the key can't see.
		return 0, &RejectedError{}
	}
	id := Row(res.Data[0]).Int("insert_id")
	if id <= 0 {
		return 0, errors.New("itflow: reply created without an id")
	}
	return id, nil
}

// FormatTimeWorked renders d as ITFlow's HH:MM:SS (hours may exceed 99).
func FormatTimeWorked(d time.Duration) string {
	s := int64(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%02d:%02d:%02d", s/3600, s/60%60, s%60)
}

// cleanReason keeps ITFlow's message short and printable.
func cleanReason(msg string) string {
	msg = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, msg))
	if r := []rune(msg); len(r) > 200 {
		msg = string(r[:200])
	}
	return msg
}
