package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LLDAPDirectory uses the LLDAP GraphQL API with a dedicated read-only or
// password-manager account. It is not connected to the public API yet.
type LLDAPDirectory struct {
	BaseURL  string
	Username string
	Password string
	Client   *http.Client
}

type lldapUser struct {
	ID     string `json:"id"`
	UUID   string `json:"uuid"`
	Groups []struct {
		Name string `json:"displayName"`
	} `json:"groups"`
}

func (u lldapUser) account() Account {
	a := Account{ID: u.UUID, Username: u.ID}
	for _, g := range u.Groups {
		a.Groups = append(a.Groups, g.Name)
	}
	return a
}

func (d *LLDAPDirectory) client() *http.Client {
	if d.Client != nil {
		return d.Client
	}
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("redirect refused")
	}}
}

func (d *LLDAPDirectory) endpoint(path string) (string, error) {
	u, err := url.Parse(d.BaseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		(u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("invalid directory URL")
	}
	return strings.TrimSuffix(u.String(), "/") + path, nil
}

func (d *LLDAPDirectory) post(ctx context.Context, path, token string, input, output any) error {
	endpoint, err := d.endpoint(path)
	if err != nil {
		return err
	}
	data, err := json.Marshal(input)
	if err != nil {
		return errors.New("directory request failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return errors.New("directory request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return errors.New("directory unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("directory request rejected (HTTP %d)", resp.StatusCode)
	}
	const maxResponse = 2 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse || json.Unmarshal(body, output) != nil {
		return errors.New("invalid directory response")
	}
	return nil
}

func (d *LLDAPDirectory) users(ctx context.Context) ([]lldapUser, error) {
	return d.usersAs(ctx, d.Username, d.Password)
}

func (d *LLDAPDirectory) usersAs(ctx context.Context, username, password string) ([]lldapUser, error) {
	if username == "" || password == "" {
		return nil, errors.New("directory service credentials missing")
	}
	var login struct {
		Token string `json:"token"`
	}
	if err := d.post(ctx, "/auth/simple/login", "", map[string]string{
		"username": username, "password": password,
	}, &login); err != nil {
		return nil, fmt.Errorf("directory service authentication failed: %w", err)
	}
	if login.Token == "" {
		return nil, errors.New("directory service authentication failed: no token")
	}
	var response struct {
		Data struct {
			Users []lldapUser `json:"users"`
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	err := d.post(ctx, "/api/graphql", login.Token, map[string]string{
		"query": `{users{id uuid groups{displayName}}}`,
	}, &response)
	if err != nil {
		return nil, fmt.Errorf("directory user lookup failed: %w", err)
	}
	if len(response.Errors) != 0 {
		return nil, fmt.Errorf("directory user lookup rejected (%s)", firstError(response.Errors))
	}
	if response.Data.Users == nil {
		return nil, errors.New("directory user lookup returned no data")
	}
	return response.Data.Users, nil
}

func (d *LLDAPDirectory) ByID(ctx context.Context, id string) (Account, error) {
	users, err := d.users(ctx)
	if err != nil {
		return Account{}, err
	}
	for _, user := range users {
		if user.UUID == id && id != "" {
			return user.account(), nil
		}
	}
	return Account{}, ErrIneligible
}

func (d *LLDAPDirectory) ByUsername(ctx context.Context, username string) (Account, error) {
	users, err := d.users(ctx)
	if err != nil {
		return Account{}, err
	}
	for _, user := range users {
		if strings.EqualFold(user.ID, username) && username != "" {
			return user.account(), nil
		}
	}
	return Account{}, ErrIneligible
}

// Authenticate checks the person's own password, then resolves the stable
// account with the dedicated service credentials. The person's session is used
// only for the login check; it must not be used to enumerate the directory.
func (d *LLDAPDirectory) Authenticate(ctx context.Context, username, password string) (Account, error) {
	if username == "" || password == "" {
		return Account{}, ErrIneligible
	}
	if err := d.loginCheck(ctx, username, password); err != nil {
		return Account{}, ErrIneligible
	}
	return d.ByUsername(ctx, username)
}

// loginCheck performs a minimal password check and nothing else.
func (d *LLDAPDirectory) loginCheck(ctx context.Context, username, password string) error {
	var login struct {
		Token string `json:"token"`
	}
	if err := d.post(ctx, "/auth/simple/login", "", map[string]string{
		"username": username, "password": password,
	}, &login); err != nil {
		return err
	}
	if login.Token == "" {
		return errors.New("no session token")
	}
	return nil
}

func firstError(errs []json.RawMessage) string {
	// Directory error text can echo request input (including credentials in
	// malformed cases), so it is never propagated verbatim.
	var e struct {
		Message string `json:"message"`
	}
	if len(errs) > 0 && json.Unmarshal(errs[0], &e) == nil && containsNoCredential(e.Message) {
		return e.Message
	}
	return "rejected"
}

func containsNoCredential(s string) bool {
	l := strings.ToLower(s)
	for _, needle := range []string{"password", "token", "secret", "credential"} {
		if strings.Contains(l, needle) {
			return false
		}
	}
	return len(s) <= 200
}
