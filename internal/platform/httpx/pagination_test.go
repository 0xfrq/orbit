package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

func TestCursorRoundTrip(t *testing.T) {
	ts := time.Date(2026, 5, 6, 7, 8, 9, 123456789, time.UTC)
	id := uuid.New()
	tok := EncodeCursor(ts, id)
	c, err := DecodeCursor(tok)
	if err != nil {
		t.Fatalf("DecodeCursor: %v", err)
	}
	if !c.CreatedAt.Equal(ts) || c.ID != id {
		t.Fatalf("cursor mismatch: %+v", c)
	}
	for _, bad := range []string{"", "!!!", "bm90LWEtY3Vyc29y", EncodeCursor(ts, id) + "x"} {
		if _, err := DecodeCursor(bad); err == nil {
			t.Fatalf("DecodeCursor(%q) should fail", bad)
		}
	}
}

func TestParsePageParams(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	p, err := ParsePageParams(r)
	if err != nil || p.Limit != defaultPageLimit || p.Cursor != nil {
		t.Fatalf("default params: %+v err=%v", p, err)
	}
	r = httptest.NewRequest(http.MethodGet, "/x?limit=50&cursor="+EncodeCursor(time.Now(), uuid.New()), nil)
	p, err = ParsePageParams(r)
	if err != nil || p.Limit != 50 || p.Cursor == nil {
		t.Fatalf("explicit params: %+v err=%v", p, err)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=abc", "cursor=bad"} {
		r = httptest.NewRequest(http.MethodGet, "/x?"+q, nil)
		if _, err := ParsePageParams(r); err == nil {
			t.Errorf("query %q should fail", q)
		}
	}
}

func TestNewListResponse(t *testing.T) {
	now := time.Now().UTC()
	type item struct {
		name string
		id   uuid.UUID
	}
	items := []item{{"a", uuid.New()}, {"b", uuid.New()}, {"c", uuid.New()}}
	resp := NewListResponse(items, 2, func(i item) (time.Time, uuid.UUID) { return now, i.id })
	if len(resp.Items) != 2 || resp.NextCursor == nil {
		t.Fatalf("unexpected page: %+v", resp)
	}
	if resp.Items[0].name != "a" || resp.Items[1].name != "b" {
		t.Fatalf("items = %v", resp.Items)
	}
	if _, err := DecodeCursor(*resp.NextCursor); err != nil {
		t.Fatalf("next cursor does not decode: %v", err)
	}
	last := NewListResponse(items[:2], 2, func(i item) (time.Time, uuid.UUID) { return now, i.id })
	if len(last.Items) != 2 || last.NextCursor != nil {
		t.Fatalf("last page: %+v", last)
	}
	empty := NewListResponse([]item(nil), 2, func(i item) (time.Time, uuid.UUID) { return now, i.id })
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("empty items must be non-nil slice: %#v", empty.Items)
	}
}

func TestValidateAndJSONEnvelope(t *testing.T) {
	type req struct {
		Email string `json:"email" validate:"required,email"`
		Count int    `json:"count" validate:"gte=1,lte=5"`
	}
	err := Validate(req{Email: "not-an-email", Count: 9})
	ae, ok := apperr.As(err)
	if !ok || ae.Kind != apperr.KindValidation || ae.Code != "VALIDATION_FAILED" {
		t.Fatalf("Validate err = %#v", err)
	}
	if ae.Fields["email"] != "must be a valid email address" {
		t.Errorf("email field = %q", ae.Fields["email"])
	}
	if len(ae.Fields["count"]) == 0 {
		t.Errorf("count field error missing")
	}
	if err := Validate(req{Email: "ops@example.com", Count: 3}); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	rec := httptest.NewRecorder()
	JSON(rec, http.StatusOK, map[string]string{"ok": "yes"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ok") {
		t.Fatalf("JSON response: %d %s", rec.Code, rec.Body.String())
	}
}
