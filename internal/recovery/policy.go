package recovery

import (
	"context"
	"errors"
	"strings"
)

var ErrIneligible = errors.New("account is not eligible for recovery")

// ErrBadCredentials is internal-only: the public page shows the same generic
// message, but logs can distinguish a wrong password from a policy denial.
var ErrBadCredentials = errors.New("directory password rejected")

// Account is a fresh directory lookup, not data supplied by a browser. ID must
// be the directory's stable identifier and must change if a user is recreated.
type Account struct {
	ID       string
	Username string
	Groups   []string
}

// Policy defaults to deny. AdminNames and ServiceNames are installation-owned
// identities, not account metadata writable by the person requesting a reset.
type Policy struct {
	RecoveryGroup string
	AdminNames    []string
	ServiceNames  []string
}

// Eligible requires an explicit recovery group and rejects all privileged or
// configured service identities even when a group was assigned accidentally.
func (p Policy) Eligible(a Account) bool {
	if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(a.Username) == "" ||
		strings.TrimSpace(p.RecoveryGroup) == "" {
		return false
	}
	username := strings.TrimSpace(a.Username)
	if equalFoldAny(username, append(append([]string{"admin", "localadmin", "svc-bind"}, p.AdminNames...), p.ServiceNames...)) {
		return false
	}
	if equalFoldAny(p.RecoveryGroup, []string{
		"lldap_admin", "lldap_password_manager", "lldap_strict_readonly", "lldap_readonly",
	}) {
		return false
	}
	found := false
	for _, group := range a.Groups {
		if equalFoldAny(group, []string{"lldap_admin", "lldap_password_manager", "lldap_strict_readonly", "lldap_readonly"}) {
			return false
		}
		if strings.EqualFold(strings.TrimSpace(group), strings.TrimSpace(p.RecoveryGroup)) {
			found = true
		}
	}
	return found
}

func equalFoldAny(value string, list []string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(item)) {
			return true
		}
	}
	return false
}

// Directory must query the live directory for every lookup. Implementations
// must not return cached claims from OIDC tokens or browser-supplied values.
type Directory interface {
	ByID(ctx context.Context, id string) (Account, error)
	ByUsername(ctx context.Context, username string) (Account, error)
	Authenticate(ctx context.Context, username, password string) (Account, error)
}

// Service applies the policy on each state transition. The service isn't
// exposed to the network. A future adapter must authenticate enrollment,
// provide CSRF protection and rate-limit before calling these methods.
type Service struct {
	Store     *Store
	Directory Directory
	Policy    Policy
}

func (s *Service) lookupID(ctx context.Context, id string) (Account, error) {
	if s == nil || s.Store == nil || s.Directory == nil || id == "" {
		return Account{}, ErrIneligible
	}
	a, err := s.Directory.ByID(ctx, id)
	if err != nil || a.ID != id || !s.Policy.Eligible(a) {
		return Account{}, ErrIneligible
	}
	return a, nil
}

// Enroll requires that the caller has just authenticated the person whose
// stable ID is passed. It replaces any previously verified address.
func (s *Service) Enroll(ctx context.Context, authenticatedID, address string) (string, error) {
	if _, err := s.lookupID(ctx, authenticatedID); err != nil {
		return "", err
	}
	return s.Store.BeginVerification(authenticatedID, address)
}

func (s *Service) Verify(ctx context.Context, authenticatedID, token string) error {
	return s.Store.Verify(authenticatedID, token)
}

// EnrollWithPassword authenticates the person's current password before
// replacing the recovery address. The public enrollment pages use this, because
// they have no trusted identity header.
func (s *Service) EnrollWithPassword(ctx context.Context, username, password, address string) (string, error) {
	if s == nil || s.Store == nil || s.Directory == nil {
		return "", ErrIneligible
	}
	a, err := s.Directory.Authenticate(ctx, username, password)
	if err != nil {
		return "", ErrBadCredentials
	}
	if !s.Policy.Eligible(a) {
		return "", ErrIneligible
	}
	return s.Store.BeginVerification(a.ID, address)
}

// ConfirmEnrollment consumes a verification link. The token proves mailbox
// control, so no portal session is required.
func (s *Service) ConfirmEnrollment(ctx context.Context, token string) (string, error) {
	id, err := s.Store.VerifyByToken(token, "")
	if err != nil {
		return "", err
	}
	if _, err := s.lookupID(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// Request requires both username and the previously verified email address.
// The submitted address is compared under the store lock, and never becomes
// the delivery destination. The public layer must use a generic response.
func (s *Service) Request(ctx context.Context, username, email string) (address, token string, err error) {
	if s == nil || s.Store == nil || s.Directory == nil || username == "" || email == "" {
		return "", "", ErrIneligible
	}
	a, err := s.Directory.ByUsername(ctx, username)
	if err != nil || !strings.EqualFold(a.Username, username) || !s.Policy.Eligible(a) {
		return "", "", ErrIneligible
	}
	return s.Store.BeginReset(a.ID, email)
}

// ConsumeAndAuthorize invalidates the token before returning a fresh account.
// The directory can still change immediately afterwards; the password writer
// must use directory-side permission enforcement, not this check alone.
func (s *Service) ConsumeAndAuthorize(ctx context.Context, token string) (Account, error) {
	if s == nil || s.Store == nil {
		return Account{}, ErrIneligible
	}
	id, err := s.Store.ConsumeReset(token)
	if err != nil {
		return Account{}, err
	}
	return s.lookupID(ctx, id)
}
