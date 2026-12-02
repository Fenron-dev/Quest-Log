package itflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// pagedITFlow serves n clients in pages and records ticket replies.
type pagedITFlow struct {
	mu      sync.Mutex
	clients int
	calls   int
	replies []map[string]any
}

func (p *pagedITFlow) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["api_key"] != testKey || r.Header.Get("X-API-Key") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/clients/read.php":
			p.calls++
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			var data []map[string]any
			for i := offset; i < p.clients && i < offset+limit; i++ {
				// ITFlow returns numbers as strings.
				data = append(data, map[string]any{"client_id": strconv.Itoa(i + 1), "client_name": fmt.Sprintf("Beispiel %d GmbH", i+1)})
			}
			if len(data) == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{"success": "False", "message": "No resource"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": "True", "count": len(data), "data": data})
		case "/api/v1/ticket_replies/create.php":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			switch toInt(body["ticket_id"]) {
			case 99:
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": "False", "message": "That ticket is closed - it takes no replies.\x00"})
			case 98:
				_ = json.NewEncoder(w).Encode(map[string]any{"success": "False", "message": "Auth success but insert query failed"})
			default:
				p.replies = append(p.replies, body)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": "True", "count": "1", "data": []map[string]any{{"insert_id": 501}}})
			}
		default:
			http.NotFound(w, r)
		}
	})
}

func TestReadAllPages(t *testing.T) {
	for _, n := range []int{0, 1, PageSize, PageSize + 1, 2*PageSize + 7} {
		p := &pagedITFlow{clients: n}
		srv := httptest.NewServer(p.handler(t))
		c, _ := New(srv.URL, testKey, srv.Client())
		rows, err := c.ReadAll(context.Background(), "clients")
		srv.Close()
		if err != nil {
			t.Fatalf("%d clients: %v", n, err)
		}
		if len(rows) != n {
			t.Fatalf("%d clients: got %d", n, len(rows))
		}
		if n > 0 && (rows[n-1].Int("client_id") != int64(n) || rows[0].String("client_name") != "Beispiel 1 GmbH") {
			t.Fatalf("rows wrong: %v", rows[n-1])
		}
		if want := n/PageSize + 1; p.calls != want {
			t.Fatalf("%d clients: %d calls, want %d", n, p.calls, want)
		}
	}
}

func TestCreateTicketReply(t *testing.T) {
	p := &pagedITFlow{}
	srv := httptest.NewServer(p.handler(t))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, srv.Client())
	ctx := context.Background()

	id, err := c.CreateTicketReply(ctx, TicketReply{TicketID: 7, ClientID: 3, HTML: "Drucker getauscht", TimeWorked: 95 * time.Minute})
	if err != nil || id != 501 {
		t.Fatalf("reply: %d, %v", id, err)
	}
	got := p.replies[0]
	if got["ticket_reply_type"] != "Internal" || got["ticket_reply_time_worked"] != "01:35:00" || toInt(got["client_id"]) != 3 || got["ticket_reply"] != "Drucker getauscht" {
		t.Fatalf("sent %v", got)
	}

	_, err = c.CreateTicketReply(ctx, TicketReply{TicketID: 99, HTML: "x", TimeWorked: time.Minute})
	var rej *RejectedError
	if !errors.As(err, &rej) || !errors.Is(err, ErrRejected) || rej.Reason != "That ticket is closed - it takes no replies." {
		t.Fatalf("closed ticket: %#v", err)
	}
	if _, err := c.CreateTicketReply(ctx, TicketReply{TicketID: 98, HTML: "x"}); !errors.Is(err, ErrRejected) {
		t.Fatalf("insert failed: %v", err)
	}
	for _, bad := range []TicketReply{{HTML: "x"}, {TicketID: 1, HTML: " "}, {TicketID: 1, HTML: "x", TimeWorked: -time.Minute}} {
		if _, err := c.CreateTicketReply(ctx, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if len(p.replies) != 1 {
		t.Fatalf("invalid replies reached ITFlow: %d", len(p.replies))
	}
}

func TestFormatTimeWorked(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                               "00:00:00",
		10 * time.Minute:                "00:10:00",
		90*time.Minute + 30*time.Second: "01:30:30",
		123 * time.Hour:                 "123:00:00",
	} {
		if got := FormatTimeWorked(d); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}

func TestRowAccessors(t *testing.T) {
	r := Row{"a": "12", "b": 7.0, "c": nil, "d": "1", "e": true, "f": "0000-00-00 00:00:00", "g": "2026-11-27 10:00:00", "h": 1.5}
	if r.Int("a") != 12 || r.Int("b") != 7 || r.Int("c") != 0 || r.Int("h") != 0 {
		t.Error("Int")
	}
	if r.String("b") != "7" || r.String("c") != "" || r.String("missing") != "" {
		t.Error("String")
	}
	if !r.Bool("d") || !r.Bool("e") || r.Bool("a") || r.Bool("c") {
		t.Error("Bool")
	}
	if r.Set("c") || r.Set("f") || !r.Set("g") {
		t.Error("Set")
	}
}
