package web

import (
	"context"
	"net/http"
)

const (
	flashCookieName   = "kudabox_flash"
	flashCookieMaxAge = 30
)

// flashMessages is the allowlist of server-side flash codes and their Russian
// user-visible messages. Arbitrary cookie values are never rendered.
var flashMessages = map[string]string{
	"event_saved":        "Изменение сохранено",
	"lease_saved":        "Аренда сохранена",
	"repair_saved":       "Ремонт сохранён",
	"share_saved":        "Доля компании подтверждена",
	"survey_saved":       "Осмотр сохранён",
	"exchange_sent":      "Начисление передано в 1С",
	"exchange_refreshed": "Статус обмена обновлён",
	"review_saved":       "Решение по конфликту сохранено",
}

func flashMessage(code string) string {
	return flashMessages[code]
}

type flashState struct {
	hadCookie bool
	code      string
	newSet    bool
}

type flashStateKey struct{}

func flashStateFrom(r *http.Request) *flashState {
	if r == nil {
		return nil
	}
	state, _ := r.Context().Value(flashStateKey{}).(*flashState)
	return state
}

// flashMessageFromRequest returns the allowlisted message stored in the
// request context by the flash middleware, or an empty string.
func flashMessageFromRequest(r *http.Request) string {
	state := flashStateFrom(r)
	if state == nil || state.code == "" {
		return ""
	}
	return flashMessage(state.code)
}

// setFlash marks the request as having produced a new flash and writes the
// allowlisted code into the short-lived cookie. Unknown codes are ignored and
// no user-authored text is ever placed in the cookie.
func setFlash(w http.ResponseWriter, r *http.Request, code string) {
	if _, ok := flashMessages[code]; !ok {
		return
	}
	if state := flashStateFrom(r); state != nil {
		state.newSet = true
	}
	secure := false
	if r != nil {
		secure = secureRequest(r, authEnvFrom(r))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookieName,
		Value:    code,
		Path:     "/",
		MaxAge:   flashCookieMaxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// flashResponseWriter emits the expired clearing cookie before response
// headers are written, unless the handler already set a new flash cookie.
type flashResponseWriter struct {
	http.ResponseWriter
	r           *http.Request
	env         *authEnv
	state       *flashState
	wroteHeader bool
}

func (w *flashResponseWriter) clearOldFlash() {
	if w.state.hadCookie && !w.state.newSet {
		clearCookie(w.ResponseWriter, flashCookieName, w.r, w.env)
	}
}

func (w *flashResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.clearOldFlash()
	w.ResponseWriter.WriteHeader(status)
}

func (w *flashResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.clearOldFlash()
	}
	return w.ResponseWriter.Write(p)
}

// withFlash reads the flash cookie before the handler runs, exposes only its
// allowlisted code through the request context, and clears the old cookie after
// the handler unless a new flash was set during the same request.
func withFlash(env *authEnv, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := &flashState{}
		if r != nil {
			if cookie, err := r.Cookie(flashCookieName); err == nil {
				state.hadCookie = true
				if _, ok := flashMessages[cookie.Value]; ok {
					state.code = cookie.Value
				}
			}
		}
		ctx := r.Context()
		ctx = context.WithValue(ctx, flashStateKey{}, state)
		framed := &flashResponseWriter{ResponseWriter: w, r: r, env: env, state: state}
		next.ServeHTTP(framed, r.WithContext(ctx))
		if !framed.wroteHeader {
			framed.wroteHeader = true
			framed.clearOldFlash()
		}
	})
}
