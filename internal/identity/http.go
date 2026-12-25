package identity

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
)

type ctxKey int

const userCtxKey ctxKey = iota

// UserFrom returns the authenticated user attached by RequireAuth.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userCtxKey).(User)
	return u, ok
}

// MustUser returns the authenticated user; handlers behind RequireAuth can
// rely on it being present.
func MustUser(ctx context.Context) User {
	u, _ := UserFrom(ctx)
	return u
}

// RequireAuth validates the Bearer access token on each request and attaches
// the active user to the request context.
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := httpx.ParseBearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="orbit"`)
			httpx.Error(w, r, apperr.Unauthorized("authentication required"))
			return
		}
		user, err := s.Authenticate(r.Context(), raw)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="orbit", error="invalid_token"`)
			httpx.Error(w, r, err)
			return
		}
		ctx := context.WithValue(r.Context(), userCtxKey, user)
		httpx.Meta(ctx).ActorID = user.ID.String()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Handler exposes the /auth endpoints.
type Handler struct {
	svc          *Service
	logger       *slog.Logger
	cookieSecure bool
}

const (
	refreshCookieName = "orbit_refresh"
	csrfHeader        = "X-Orbit-CSRF"
	csrfValue         = "orbit-console"
	refreshCookiePath = "/api/v1/auth"
)

func NewHandler(svc *Service, logger *slog.Logger, cookieSecure bool) *Handler {
	return &Handler{svc: svc, logger: logger, cookieSecure: cookieSecure}
}

// Mount registers public and protected auth routes under r (expected to be
// the /api/v1/auth router).
func (h *Handler) Mount(r chi.Router) {
	r.Post("/register", h.register)
	r.Post("/login", h.login)
	r.Post("/refresh", h.refresh)
	r.Post("/logout", h.logout)
	r.Group(func(r chi.Router) {
		r.Use(h.svc.RequireAuth)
		r.Get("/me", h.me)
		r.Post("/password", h.changePassword)
	})
}

type registerRequest struct {
	Email       string `json:"email" validate:"required,email,max=320"`
	Password    string `json:"password" validate:"required,min=12,max=128"`
	DisplayName string `json:"display_name" validate:"required,min=1,max=100"`
}

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	res, err := h.svc.Register(r.Context(), req.Email, req.Password, req.DisplayName, sessionMeta(r))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	h.deliver(w, r, http.StatusCreated, res)
}

type loginRequest struct {
	Email    string `json:"email" validate:"required,email,max=320"`
	Password string `json:"password" validate:"required,max=128"`
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	res, err := h.svc.Login(r.Context(), req.Email, req.Password, sessionMeta(r))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	h.deliver(w, r, http.StatusOK, res)
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if err := decodeOptional(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	cli := isCLI(r)
	token := req.RefreshToken
	fromCookie := false
	if token == "" {
		c, err := r.Cookie(refreshCookieName)
		if err != nil {
			httpx.Error(w, r, invalidRefresh())
			return
		}
		if r.Header.Get(csrfHeader) != csrfValue {
			httpx.Error(w, r, apperr.Forbidden("missing CSRF header for cookie-authenticated refresh"))
			return
		}
		token = c.Value
		fromCookie = true
	}
	res, err := h.svc.Refresh(r.Context(), token, sessionMeta(r))
	if err != nil {
		if fromCookie {
			h.clearCookie(w)
		}
		httpx.Error(w, r, err)
		return
	}
	if cli {
		httpx.JSON(w, http.StatusOK, res)
		return
	}
	h.setCookie(w, res.RefreshToken, res.RefreshExpiresAt)
	res.RefreshToken = ""
	httpx.JSON(w, http.StatusOK, res)
}

type logoutRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	var req logoutRequest
	if err := decodeOptional(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	token := req.RefreshToken
	if token == "" {
		if c, err := r.Cookie(refreshCookieName); err == nil {
			if r.Header.Get(csrfHeader) != csrfValue {
				httpx.Error(w, r, apperr.Forbidden("missing CSRF header for cookie-authenticated logout"))
				return
			}
			token = c.Value
		}
	}
	if err := h.svc.Logout(r.Context(), token); err != nil {
		httpx.Error(w, r, err)
		return
	}
	h.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	user := MustUser(r.Context())
	profile, err := h.svc.Profile(r.Context(), user.ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, profile)
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password" validate:"required,max=128"`
	NewPassword     string `json:"new_password" validate:"required,min=12,max=128"`
}

func (h *Handler) changePassword(w http.ResponseWriter, r *http.Request) {
	var req changePasswordRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	user := MustUser(r.Context())
	if err := h.svc.ChangePassword(r.Context(), user.ID, req.CurrentPassword, req.NewPassword); err != nil {
		httpx.Error(w, r, err)
		return
	}
	h.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// deliver writes the auth response: browsers receive the refresh token only in
// an HttpOnly cookie; CLI clients (X-Orbit-Client: cli) receive it in JSON.
func (h *Handler) deliver(w http.ResponseWriter, r *http.Request, status int, res AuthResult) {
	if isCLI(r) {
		httpx.JSON(w, status, res)
		return
	}
	h.setCookie(w, res.RefreshToken, res.RefreshExpiresAt)
	res.RefreshToken = ""
	httpx.JSON(w, status, res)
}

func (h *Handler) setCookie(w http.ResponseWriter, raw string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookieName, Value: raw, Path: refreshCookiePath, Expires: expires,
		MaxAge: int(time.Until(expires).Seconds()), HttpOnly: true, Secure: h.cookieSecure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (h *Handler) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: refreshCookieName, Value: "", Path: refreshCookiePath, MaxAge: -1,
		HttpOnly: true, Secure: h.cookieSecure, SameSite: http.SameSiteStrictMode,
	})
}

func isCLI(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Orbit-Client")), "cli")
}

func sessionMeta(r *http.Request) SessionMeta {
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		ip = host
	}
	return SessionMeta{UserAgent: r.UserAgent(), IP: ip}
}

// decodeOptional decodes a JSON body when present and tolerates an empty body.
func decodeOptional(r *http.Request, dst any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	err := httpx.DecodeJSON(r, dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
