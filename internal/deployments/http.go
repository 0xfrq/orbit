package deployments

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
)

type Handler struct {
	svc    *Service
	orgs   *organizations.Service
	logger *slog.Logger
}

func NewHandler(svc *Service, orgs *organizations.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, orgs: orgs, logger: logger}
}

// Mount registers standard deployment endpoints on a protected /api/v1 router.
func (h *Handler) Mount(r chi.Router) {
	r.Post("/applications/{applicationID}/deployments", h.create)
	r.Get("/applications/{applicationID}/deployments", h.list)
	r.Post("/applications/{applicationID}/rollback", h.rollback)
	r.Get("/deployments/{deploymentID}", h.get)
	r.Post("/deployments/{deploymentID}/cancel", h.cancel)
	r.Get("/deployments/{deploymentID}/events", h.events)
	r.Get("/deployments/{deploymentID}/logs", h.logs)
	r.Get("/organizations/{organizationID}/operations", h.operations)
}

// MountStream registers long-lived SSE routes separately so HTTP timeouts do
// not terminate log/status streams.
func (h *Handler) MountStream(r chi.Router) {
	r.Get("/deployments/{deploymentID}/stream", h.stream)
}

func requestHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

type createRequest struct {
	EnvironmentID string `json:"environment_id" validate:"required,uuid"`
	Branch        string `json:"branch" validate:"omitempty,max=120"`
	CommitSHA     string `json:"commit_sha" validate:"omitempty,len=40,hexadecimal"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req createRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	envID, _ := uuid.Parse(req.EnvironmentID)
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	hash := requestHash("POST", "/api/v1/applications/"+appID.String()+"/deployments", envID.String(), req.Branch, strings.ToLower(req.CommitSHA))
	dep, replayed, err := h.svc.CreateDeployment(r.Context(), identity.MustUser(r.Context()).ID, CreateInput{
		ApplicationID: appID, EnvironmentID: envID, Branch: req.Branch, CommitSHA: req.CommitSHA,
		IdempotencyKey: key, RequestHash: hash,
	})
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	httpx.JSON(w, status, dep)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	page, err := httpx.ParsePageParams(r)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("limit", err.Error()))
		return
	}
	var envID *uuid.UUID
	if raw := r.URL.Query().Get("environment_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Error(w, r, apperr.Invalid("environment_id", "must be a UUID"))
			return
		}
		envID = &id
	}
	var cur *Cursor
	if page.Cursor != nil {
		cur = &Cursor{At: page.Cursor.CreatedAt, ID: page.Cursor.ID}
	}
	rows, err := h.svc.List(r.Context(), appID, identity.MustUser(r.Context()).ID, envID, page.Limit+1, cur)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	resp := httpx.NewListResponse(rows, page.Limit, func(d Deployment) (time.Time, uuid.UUID) { return d.CreatedAt, d.ID })
	httpx.JSON(w, http.StatusOK, resp)
}

type rollbackRequest struct {
	EnvironmentID      string `json:"environment_id" validate:"omitempty,uuid"`
	TargetDeploymentID string `json:"target_deployment_id" validate:"omitempty,uuid"`
}

func (h *Handler) rollback(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req rollbackRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	in := RollbackInput{ApplicationID: appID}
	if req.EnvironmentID != "" {
		in.EnvironmentID, _ = uuid.Parse(req.EnvironmentID)
	}
	if req.TargetDeploymentID != "" {
		id, _ := uuid.Parse(req.TargetDeploymentID)
		in.TargetDeploymentID = &id
	}
	in.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	in.RequestHash = requestHash("POST", "/api/v1/applications/"+appID.String()+"/rollback", req.EnvironmentID, req.TargetDeploymentID)
	dep, replayed, err := h.svc.Rollback(r.Context(), identity.MustUser(r.Context()).ID, in)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	httpx.JSON(w, status, dep)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	depID, err := httpx.PathUUID(r, "deploymentID", "deployment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	dep, err := h.svc.Get(r.Context(), depID, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, dep)
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) {
	depID, err := httpx.PathUUID(r, "deploymentID", "deployment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	dep, err := h.svc.Cancel(r.Context(), identity.MustUser(r.Context()).ID, depID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusAccepted, dep)
}

func queryInt64(r *http.Request, name string, def int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New(name + " must be a non-negative integer")
	}
	return n, nil
}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	depID, err := httpx.PathUUID(r, "deploymentID", "deployment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	after, err := queryInt64(r, "after_seq", 0)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("after_seq", err.Error()))
		return
	}
	limit64, err := queryInt64(r, "limit", 200)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("limit", err.Error()))
		return
	}
	items, err := h.svc.ListEvents(r.Context(), depID, identity.MustUser(r.Context()).ID, after, int(limit64))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var next int64 = after
	if len(items) > 0 {
		next = items[len(items)-1].Seq
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items, "next_seq": next})
}

func (h *Handler) logs(w http.ResponseWriter, r *http.Request) {
	depID, err := httpx.PathUUID(r, "deploymentID", "deployment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	after, err := queryInt64(r, "after_id", 0)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("after_id", err.Error()))
		return
	}
	tail64, err := queryInt64(r, "tail", 0)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("tail", err.Error()))
		return
	}
	limit64, err := queryInt64(r, "limit", 500)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("limit", err.Error()))
		return
	}
	items, err := h.svc.ListLogs(r.Context(), depID, identity.MustUser(r.Context()).ID, after, int(tail64), int(limit64))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var next int64 = after
	if len(items) > 0 {
		next = items[len(items)-1].ID
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items, "next_id": next})
}

func (h *Handler) operations(w http.ResponseWriter, r *http.Request) {
	orgID, err := httpx.PathUUID(r, "organizationID", "organization")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	ov, err := h.svc.Operations(r.Context(), orgID, identity.MustUser(r.Context()).ID, 30*time.Second)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, ov)
}

// stream is an SSE endpoint streaming deployment snapshots, lifecycle events
// and log lines until the deployment settles and drains. Clients authenticate
// with the normal Authorization header (use fetch streaming, not EventSource).
// Resume cursors are query parameters after_seq and after_log.
func (h *Handler) stream(w http.ResponseWriter, r *http.Request) {
	depID, err := httpx.PathUUID(r, "deploymentID", "deployment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	actorID := identity.MustUser(r.Context()).ID
	// Authorize before switching protocols.
	initial, err := h.svc.Get(r.Context(), depID, actorID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.Error(w, r, apperr.Unavailable("STREAMING_UNSUPPORTED", "streaming is not supported by this connection"))
		return
	}
	afterSeq, _ := queryInt64(r, "after_seq", 0)
	afterLog, _ := queryInt64(r, "after_log", 0)
	tail, _ := queryInt64(r, "tail", 100)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	writeSSE := func(event string, v any) {
		raw, mErr := json.Marshal(v)
		if mErr != nil {
			return
		}
		_, _ = w.Write([]byte("event: " + event + "\ndata: "))
		_, _ = w.Write(raw)
		_, _ = w.Write([]byte("\n\n"))
		flusher.Flush()
	}

	writeSSE("deployment", initial)
	if afterLog == 0 && tail > 0 {
		if logs, _ := h.svc.listLogsInternal(r.Context(), depID, 0, int(tail), 500); len(logs) > 0 {
			for _, l := range logs {
				writeSSE("log", l)
			}
			afterLog = logs[len(logs)-1].ID
		}
	}

	ctx := r.Context()
	deadline := time.Now().Add(30 * time.Minute)
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	lastHB := time.Now()
	emptyTicks := 0
	lastStatus := initial.Status
	lastUpdated := initial.UpdatedAt

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if time.Now().After(deadline) {
			writeSSE("error", map[string]string{"code": "STREAM_TIMEOUT", "message": "stream duration limit reached"})
			return
		}
		progressed := false
		cur, gErr := h.svc.GetRecord(ctx, depID)
		if gErr != nil {
			writeSSE("error", map[string]string{"code": "STREAM_BACKEND_ERROR", "message": "deployment state is temporarily unavailable"})
			return
		}
		if cur.Status != lastStatus || !cur.UpdatedAt.Equal(lastUpdated) {
			lastStatus, lastUpdated = cur.Status, cur.UpdatedAt
			writeSSE("deployment", cur)
			progressed = true
		}
		if evs, lErr := h.svc.listEventsInternal(ctx, depID, afterSeq, 200); lErr == nil && len(evs) > 0 {
			for _, e := range evs {
				writeSSE("event", e)
			}
			afterSeq = evs[len(evs)-1].Seq
			progressed = true
		}
		if logs, lErr := h.svc.listLogsInternal(ctx, depID, afterLog, 0, 500); lErr == nil && len(logs) > 0 {
			for _, l := range logs {
				writeSSE("log", l)
			}
			afterLog = logs[len(logs)-1].ID
			progressed = true
		}
		if progressed {
			emptyTicks = 0
		} else {
			emptyTicks++
		}
		if cur.Status.Settled() && emptyTicks >= 2 {
			writeSSE("done", map[string]any{"status": cur.Status, "after_seq": afterSeq, "after_log": afterLog})
			return
		}
		if time.Since(lastHB) > 10*time.Second {
			_, _ = w.Write([]byte(": keep-alive\n\n"))
			flusher.Flush()
			lastHB = time.Now()
		}
	}
}
