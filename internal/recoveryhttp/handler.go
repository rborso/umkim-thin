// Package recoveryhttp is the public recovery front end. It never holds a
// directory write credential: password changes are delegated to an internal
// writer over a local Unix socket, which revalidates the ticket and the policy.
package recoveryhttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rborso/umkim-thin/internal/accountmail"
	"github.com/rborso/umkim-thin/internal/recovery"
)

type Config struct {
	BaseURL string // https://auth.example.com/recover
	Path    string // /recover
	Sender  accountmail.Sender
	Service *recovery.Service
	Writer  string // Unix socket path
	Limiter func(key string) bool
	Timeout time.Duration
	// AllowHTTP is for loopback tests only. Production never sets it.
	AllowHTTP bool
}

type Handler struct {
	cfg  Config
	base *url.URL
	tpl  map[string]*template.Template
}

func New(cfg Config) (*Handler, error) {
	if cfg.Path == "" || !strings.HasPrefix(cfg.Path, "/") || strings.HasSuffix(cfg.Path, "/") {
		return nil, errors.New("recovery path must start with / and not end with /")
	}
	if !strings.HasSuffix(cfg.BaseURL, cfg.Path) {
		return nil, errors.New("recovery BaseURL must end in the path")
	}
	if !strings.HasPrefix(cfg.BaseURL, "https://") && !(cfg.AllowHTTP && strings.HasPrefix(cfg.BaseURL, "http://127.0.0.1:")) {
		return nil, errors.New("recovery BaseURL must be HTTPS (HTTP is allowed only for loopback tests)")
	}
	if cfg.Sender == nil || cfg.Service == nil || cfg.Writer == "" || cfg.Limiter == nil {
		return nil, errors.New("recovery handler is missing a required component")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 20 * time.Second
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, errors.New("invalid recovery BaseURL")
	}
	h := &Handler{cfg: cfg, base: base, tpl: map[string]*template.Template{}}
	for name, body := range pages {
		h.tpl[name] = template.Must(template.New(name).Parse(layout(body)))
	}
	return h, nil
}

func layout(body string) string {
	return `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="referrer" content="no-referrer"><meta name="robots" content="noindex">` +
		`<title>{{.Title}}</title></head><body><main><h1>{{.Title}}</h1>` +
		`{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}` +
		`{{if .Message}}<p role="status">{{.Message}}</p>{{end}}` + body +
		`</main></body></html>`
}

var pages = map[string]string{
	"reset": `{{if .Action}}<form method="post" action="{{.Action}}">
<label>Username <input name="username" autocomplete="username" required></label>
<label>Recovery email <input name="email" type="email" autocomplete="email" required></label>
<button type="submit">Email me a reset link</button></form>{{end}}`,
	"set": `{{if .Action}}<form method="post" action="{{.Action}}">
<input type="hidden" name="token" value="{{.Token}}">
<label>New password <input name="password" type="password" autocomplete="new-password" required></label>
<label>Repeat it <input name="confirm" type="password" autocomplete="new-password" required></label>
<button type="submit">Change password</button></form>{{end}}`,
	"enroll": `{{if .Action}}<form method="post" action="{{.Action}}">
<label>Username <input name="username" autocomplete="username" required></label>
<label>Current password <input name="password" type="password" autocomplete="current-password" required></label>
<label>Recovery email <input name="email" type="email" autocomplete="email" required></label>
<button type="submit">Send confirmation</button></form>{{end}}`,
	"verify": `{{if .Action}}<form method="post" action="{{.Action}}">
<input type="hidden" name="token" value="{{.Token}}">
<button type="submit">Confirm this recovery email</button></form>{{end}}`,
}

type pageData struct {
	Title, Message, Error, Action, Token string
}

func (h *Handler) render(w http.ResponseWriter, name string, data pageData) {
	t, ok := h.tpl[name]
	if !ok {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	if err := t.Execute(w, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

const genericSent = "If those details match an eligible account with a verified recovery address, an email has been sent."

func (h *Handler) Register(mux *http.ServeMux) {
	p := h.cfg.Path
	mux.HandleFunc("GET "+p+"/reset", h.resetPage)
	mux.HandleFunc("POST "+p+"/reset/request", h.requestReset)
	mux.HandleFunc("GET "+p+"/set", h.setPage)
	mux.HandleFunc("POST "+p+"/set", h.setSubmit)
	mux.HandleFunc("GET "+p+"/enroll", h.enrollPage)
	mux.HandleFunc("POST "+p+"/enroll", h.enrollSubmit)
	mux.HandleFunc("GET "+p+"/verify", h.verifyPage)
	mux.HandleFunc("POST "+p+"/verify", h.verifySubmit)
}

func (h *Handler) resetPage(w http.ResponseWriter, _ *http.Request) {
	h.render(w, "reset", pageData{Title: "Reset your password", Action: h.cfg.Path + "/reset/request"})
}

func (h *Handler) setPage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if !validToken(token) {
		h.render(w, "set", pageData{Title: "Choose a new password", Error: "This reset link is invalid or expired. Request a new one."})
		return
	}
	h.render(w, "set", pageData{Title: "Choose a new password", Action: h.cfg.Path + "/set", Token: token})
}

func (h *Handler) enrollPage(w http.ResponseWriter, _ *http.Request) {
	h.render(w, "enroll", pageData{Title: "Set a recovery email", Action: h.cfg.Path + "/enroll"})
}

func (h *Handler) verifyPage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if !validToken(token) {
		h.render(w, "verify", pageData{Title: "Confirm your recovery email", Error: "This confirmation link is invalid or expired."})
		return
	}
	h.render(w, "verify", pageData{Title: "Confirm your recovery email", Action: h.cfg.Path + "/verify", Token: token})
}

// validToken bounds an opaque base64url token before it reaches the store.
func validToken(t string) bool {
	return len(t) >= 40 && len(t) <= 64 && strings.TrimSpace(t) == t &&
		!strings.ContainsAny(t, " \t\r\n\"'<>&")
}

func postValue(r *http.Request, key string, max int) string {
	v := strings.TrimSpace(r.PostFormValue(key))
	if len(v) > max {
		return ""
	}
	return v
}

func clientKey(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// sameOrigin accepts only a browser form post from the public site. It compares
// the Origin against the configured public URL's host, not the request Host:
// behind an ingress the Host the pod sees can differ from the browser's, and a
// forwarded header must not decide the security property.
func (h *Handler) sameOrigin(r *http.Request) bool {
	// Modern browsers send Sec-Fetch-Site on form posts. The form is rendered by
	// this service, so a same-origin/none fetch is the expected case; a
	// cross-site one is refused regardless of Origin.
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "cross-site", "same-site":
		logRequestRefusal(r, h.base)
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // curl, CLI, or a client that omits the header
	}
	// Some privacy setups and proxies send "null". The response that matters is
	// still guarded by the password re-check (enroll) or a single-use emailed
	// token (reset); it is not an authentication bypass. Accept it, but log it so
	// a genuinely cross-origin caller is visible.
	if origin == "null" {
		log.Printf("recovery accepted opaque origin from %s", clientKey(r))
		return true
	}
	u, err := url.Parse(origin)
	ok := err == nil && strings.EqualFold(u.Scheme, h.base.Scheme) && strings.EqualFold(u.Host, h.base.Host)
	if !ok {
		logRequestRefusal(r, h.base)
	}
	return ok
}

func logRequestRefusal(r *http.Request, base *url.URL) {
	log.Printf("recovery refused origin %q fetch-site %q (expected %s://%s)",
		r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"), base.Scheme, base.Host)
}

func (h *Handler) requestReset(w http.ResponseWriter, r *http.Request) {
	if !h.sameOrigin(r) {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.render(w, "reset", pageData{Title: "Reset your password", Message: genericSent})
		return
	}
	username := postValue(r, "username", 128)
	email := postValue(r, "email", 254)
	if username != "" && email != "" && h.cfg.Limiter("reset:"+clientKey(r)) {
		if to, token, err := h.cfg.Service.Request(r.Context(), username, email); err == nil {
			h.send(to, accountmail.Message{
				Subject: "Reset your umkim-thin password",
				Body: "Use this link within 20 minutes to choose a new password:\r\n\r\n" +
					h.cfg.BaseURL + "/set?token=" + token +
					"\r\n\r\nIf you did not ask, ignore this message.\r\n",
			})
		}
	}
	h.render(w, "reset", pageData{Title: "Check your email", Message: genericSent})
}

func (h *Handler) setSubmit(w http.ResponseWriter, r *http.Request) {
	if !h.sameOrigin(r) {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.render(w, "set", pageData{Title: "Choose a new password", Error: "Invalid request."})
		return
	}
	token := postValue(r, "token", 128)
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("confirm")
	retry := func(msg string) {
		h.render(w, "set", pageData{Title: "Choose a new password", Action: h.cfg.Path + "/set", Token: token, Error: msg})
	}
	if !validToken(token) {
		retry("This reset link is invalid or expired. Request a new one.")
		return
	}
	if len(password) < 8 || len(password) > 128 || password != confirm || strings.ContainsAny(password, "\r\n\x00") {
		retry("Use a new password of 8–128 characters on one line.")
		return
	}
	if !h.cfg.Limiter("set:" + clientKey(r)) {
		retry("Too many attempts. Wait a few minutes and request a fresh link.")
		return
	}
	if err := h.callWriter(r.Context(), token, password); err != nil {
		retry("That link is invalid, expired, or the account is no longer eligible. Request a new link.")
		return
	}
	h.render(w, "set", pageData{Title: "Password changed", Message: "Your directory password has been changed. Sign in again. Existing sessions in some apps may remain active until they expire."})
}

func (h *Handler) enrollSubmit(w http.ResponseWriter, r *http.Request) {
	if !h.sameOrigin(r) {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.render(w, "enroll", pageData{Title: "Set a recovery email", Error: "Invalid request."})
		return
	}
	username := postValue(r, "username", 128)
	password := r.PostFormValue("password")
	address := postValue(r, "email", 254)
	retry := func(msg string) {
		h.render(w, "enroll", pageData{Title: "Set a recovery email", Action: h.cfg.Path + "/enroll", Error: msg})
	}
	if username == "" || len(password) > 1024 || address == "" || !h.cfg.Limiter("enroll:"+clientKey(r)) {
		retry("Enter your username, current password, and recovery email.")
		return
	}
	token, err := h.cfg.Service.EnrollWithPassword(r.Context(), username, password, address)
	if err != nil {
		// Generic: a wrong password and an ineligible account look the same.
		logEnrollFailure(err)
		retry("Those details could not be used for recovery enrollment.")
		return
	}
	h.send(address, accountmail.Message{
		Subject: "Confirm your umkim-thin recovery email",
		Body: "Confirm this address as your recovery email within 24 hours:\r\n\r\n" +
			h.cfg.BaseURL + "/verify?token=" + token + "\r\n\r\nIf you did not ask, ignore this message.\r\n",
	})
	h.render(w, "enroll", pageData{Title: "Check your email", Message: "A confirmation link was sent to that address. It expires in 24 hours."})
}

func (h *Handler) verifySubmit(w http.ResponseWriter, r *http.Request) {
	if !h.sameOrigin(r) {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.render(w, "verify", pageData{Title: "Confirm your recovery email", Error: "Invalid request."})
		return
	}
	token := postValue(r, "token", 128)
	if !validToken(token) || !h.cfg.Limiter("verify:"+clientKey(r)) {
		h.render(w, "verify", pageData{Title: "Confirm your recovery email", Error: "This confirmation link is invalid or expired."})
		return
	}
	if _, err := h.cfg.Service.ConfirmEnrollment(r.Context(), token); err != nil {
		h.render(w, "verify", pageData{Title: "Confirm your recovery email", Error: "This confirmation link is invalid or expired."})
		return
	}
	h.render(w, "verify", pageData{Title: "Recovery email confirmed", Message: "This address is now your verified recovery email. Password recovery works only if the operator has enabled it."})
}

func (h *Handler) send(to string, message accountmail.Message) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), h.cfg.Timeout)
		defer cancel()
		if err := h.cfg.Sender.Send(ctx, to, message); err != nil {
			logMailFailure(err)
		}
	}()
}

type writerRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}
type writerResponse struct {
	OK bool `json:"ok"`
}

func (h *Handler) callWriter(ctx context.Context, token, password string) error {
	ctx, cancel := context.WithTimeout(ctx, h.cfg.Timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", h.cfg.Writer)
	if err != nil {
		return errors.New("password writer unavailable")
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	body, _ := json.Marshal(writerRequest{Token: token, Password: password})
	if _, err := conn.Write(append(body, '\n')); err != nil {
		return errors.New("password writer unavailable")
	}
	var resp writerResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil || !resp.OK {
		return errors.New("password change refused")
	}
	_ = fmt.Sprint() // keep fmt imported for future diagnostics
	return nil
}
