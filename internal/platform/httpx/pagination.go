package httpx

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Cursor is a keyset pagination position ordered by (created_at DESC, id DESC).
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// EncodeCursor makes an opaque URL-safe cursor.
func EncodeCursor(t time.Time, id uuid.UUID) string {
	raw := t.UTC().Format(time.RFC3339Nano) + "|" + id.String()
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// DecodeCursor parses a cursor previously produced by EncodeCursor.
func DecodeCursor(s string) (Cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, errors.New("invalid cursor")
	}
	ts, idStr, ok := strings.Cut(string(raw), "|")
	if !ok {
		return Cursor{}, errors.New("invalid cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return Cursor{}, errors.New("invalid cursor")
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return Cursor{}, errors.New("invalid cursor")
	}
	return Cursor{CreatedAt: t, ID: id}, nil
}

// PageParams are the parsed common pagination query parameters.
type PageParams struct {
	Limit  int
	Cursor *Cursor
}

const (
	defaultPageLimit = 20
	maxPageLimit     = 100
)

// ParsePageParams reads limit and cursor from the query string. An empty
// cursor returns a nil Cursor (first page).
func ParsePageParams(r *http.Request) (PageParams, error) {
	q := r.URL.Query()
	p := PageParams{Limit: defaultPageLimit}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxPageLimit {
			return p, errors.New("limit must be between 1 and 100")
		}
		p.Limit = n
	}
	if raw := q.Get("cursor"); raw != "" {
		c, err := DecodeCursor(raw)
		if err != nil {
			return p, err
		}
		p.Cursor = &c
	}
	return p, nil
}

// ListResponse is the standard paginated list envelope. Items is never null.
type ListResponse[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

// NewListResponse builds a page from up to limit+1 rows: a full extra row
// signals that another page exists and its cursor is derived from row limit-1.
// Use with queries that ORDER BY created_at DESC, id DESC and fetch limit+1.
func NewListResponse[T any](rows []T, limit int, key func(T) (time.Time, uuid.UUID)) ListResponse[T] {
	resp := ListResponse[T]{Items: rows}
	if len(rows) > limit {
		resp.Items = rows[:limit]
		t, id := key(resp.Items[limit-1])
		next := EncodeCursor(t, id)
		resp.NextCursor = &next
	}
	if resp.Items == nil {
		resp.Items = []T{}
	}
	return resp
}
