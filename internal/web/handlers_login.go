package web

import (
	"bytes"
	"crypto/subtle"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

//go:embed templates/layout.html templates/login.html
var loginTemplateFiles embed.FS

var loginTemplate = template.Must(template.ParseFS(loginTemplateFiles, "templates/layout.html", "templates/login.html"))

// dummyPasswordHash is a valid bcrypt hash used only to equalize work for
// unknown usernames. It is distinct from every seeded user hash and is not a
// credential.
var dummyPasswordHash = []byte("$2a$10$YRj5VtQbnqwLCAm9eUmbB.SorGkLYb/7X4H7cNZojP5irFJdMBhla")

const maxLoginBodyBytes = 64 << 10

type loginPageData struct {
	Title     string
	Error     string
	Username  string
	CSRFToken string
	Shell     shellData
}

func handleLoginGet(w http.ResponseWriter, r *http.Request) {
	token, err := ensureLoginCSRFCookie(w, r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	renderLoginPage(w, r, http.StatusOK, token, "", "")
}

func handleLoginPost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)
	if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "Слишком большой запрос", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Некорректная форма", http.StatusBadRequest)
		return
	}
	if err := validateLoginCSRF(r); err != nil {
		WriteAuthError(w, err)
		return
	}
	csrfToken := loginCSRFFromCookie(r)

	username := strings.ToLower(strings.TrimSpace(r.PostFormValue("username")))
	password := r.PostFormValue("password")
	if username == "" || password == "" {
		renderLoginPage(w, r, http.StatusUnauthorized, csrfToken, username, "Неверный логин или пароль")
		return
	}

	env := authEnvFrom(r)
	if env == nil || env.db == nil {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}

	var userID int64
	var passwordHash string
	var role string
	var active bool
	err := env.db.QueryRow(r.Context(), `
		SELECT id, password_hash, role, is_active
		FROM users WHERE username = $1`, username).
		Scan(&userID, &passwordHash, &role, &active)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
			renderLoginPage(w, r, http.StatusUnauthorized, csrfToken, username, "Неверный логин или пароль")
			return
		}
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil || !active {
		renderLoginPage(w, r, http.StatusUnauthorized, csrfToken, username, "Неверный логин или пароль")
		return
	}

	sessionToken, err := randomToken()
	if err != nil {
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}
	sessionCSRF, err := randomToken()
	if err != nil {
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}
	ttlSeconds := int64(env.sessionTTL.Seconds())
	if _, err := env.db.Exec(r.Context(), `
		INSERT INTO sessions (token_hash, user_id, csrf_token, expires_at, last_seen_at)
		VALUES ($1, $2, $3, now() + ($4::bigint * interval '1 second'), now())`,
		hashSessionToken(sessionToken), userID, sessionCSRF, ttlSeconds); err != nil {
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sessionToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   secureRequest(r, env),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttlSeconds),
		Expires:  time.Now().Add(env.sessionTTL),
	})
	clearCookie(w, CSRFCookieName, r, env)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func handleLogout(w http.ResponseWriter, r *http.Request) {
	env := authEnvFrom(r)
	if env == nil || env.db == nil {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	info, err := loadSession(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if _, err := env.db.Exec(r.Context(), `UPDATE sessions SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, info.SessionID); err != nil {
		WriteAuthError(w, fmt.Errorf("revoke session: %w", err))
		return
	}
	clearCookie(w, SessionCookieName, r, env)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func handlePhoto(w http.ResponseWriter, r *http.Request) {
	env := authEnvFrom(r)
	if env == nil || env.db == nil {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	_, role, err := CurrentAuthor(r)
	if err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			// Photo routes deny unauthenticated access as forbidden.
			WriteAuthError(w, ErrForbidden)
			return
		}
		WriteAuthError(w, err)
		return
	}
	if !Can(role, ActionViewPhoto) {
		WriteAuthError(w, ErrForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}

	var storedPath, mime string
	var surveyID, containerID int64
	err = env.db.QueryRow(r.Context(), `
		SELECT p.stored_path, p.mime, s.id, s.container_id
		FROM photos p
		JOIN surveys s ON s.id = p.survey_id
		WHERE p.id = $1`, id).
		Scan(&storedPath, &mime, &surveyID, &containerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("load photo: %w", err))
		return
	}
	scope := RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: containerID,
		PhotoID:           id,
		SurveyID:          surveyID,
	}
	if err := Authorize(role, ActionViewPhoto, scope); err != nil {
		WriteAuthError(w, err)
		return
	}
	if strings.TrimSpace(env.photoDir) == "" {
		http.Error(w, "Хранилище фото недоступно", http.StatusServiceUnavailable)
		return
	}
	fullPath, err := safePhotoPath(env.photoDir, storedPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("open photo: %w", err))
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		http.NotFound(w, r)
		return
	}

	ext := ".bin"
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=\"photo-%d%s\"", id, ext))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}

func safePhotoPath(baseDir, storedPath string) (string, error) {
	cleanRel := filepath.Clean(filepath.FromSlash(storedPath))
	if cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(os.PathSeparator)) {
		return "", errors.New("invalid stored path")
	}
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	fullAbs, err := filepath.Abs(filepath.Join(baseAbs, cleanRel))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(baseAbs, fullAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("stored path escapes photo dir")
	}
	return fullAbs, nil
}

func ensureLoginCSRFCookie(w http.ResponseWriter, r *http.Request) (string, error) {
	if cookie, err := r.Cookie(CSRFCookieName); err == nil && strings.TrimSpace(cookie.Value) != "" {
		return cookie.Value, nil
	}
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	env := authEnvFrom(r)
	http.SetCookie(w, &http.Cookie{
		Name:     CSRFCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   secureRequest(r, env),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(loginCSRFCookieTTL.Seconds()),
		Expires:  time.Now().Add(loginCSRFCookieTTL),
	})
	return token, nil
}

func validateLoginCSRF(r *http.Request) error {
	cookie, err := r.Cookie(CSRFCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return ErrInvalidCSRF
	}
	submitted := r.PostFormValue("csrf_token")
	if strings.TrimSpace(submitted) == "" {
		return ErrInvalidCSRF
	}
	if subtle.ConstantTimeCompare([]byte(submitted), []byte(cookie.Value)) != 1 {
		return ErrInvalidCSRF
	}
	return nil
}

func loginCSRFFromCookie(r *http.Request) string {
	cookie, err := r.Cookie(CSRFCookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func clearCookie(w http.ResponseWriter, name string, r *http.Request, env *authEnv) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secureRequest(r, env),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
}

func renderLoginPage(w http.ResponseWriter, r *http.Request, status int, csrfToken, username, message string) {
	shell := shellDataFor("", "", "", cookieTheme(r), nil)
	shell.ShowShell = false
	shell.ShowLogout = false
	shell.IncludeSurveyJS = false
	var buf bytes.Buffer
	err := loginTemplate.ExecuteTemplate(&buf, "layout", loginPageData{
		Title:     "Вход - Kudabox",
		Error:     message,
		Username:  username,
		CSRFToken: csrfToken,
		Shell:     shell,
	})
	if err != nil {
		http.Error(w, "Внутренняя ошибка", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
