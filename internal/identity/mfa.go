package identity

import (
	"fmt"
	"regexp"
	"strings"
)

// MFARequiredGroup is the directory group that the identity chart's optional
// mode challenges for a second factor. Enrollment is a user decision; an
// administrator can remove the membership (opting a person out) or reset a
// lost device.
const MFARequiredGroup = "mfa-required"

// MFAExcludedGroup records a deliberate opt-out. The reconcile loop adds every
// enrolled user to mfa-required (enrolment in the portal is an opt-in), so
// without a marker an administrator could not turn enforcement off for a person
// who keeps their device. The identity chart does not use this group.
const MFAExcludedGroup = "mfa-excluded"

// safeUsername bounds what may be passed to the Authelia CLI and the directory
// mutations. LLDAP ids are simple; anything else is rejected rather than
// interpreted.
var safeUsername = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,63}$`)

// ValidateUsername rejects a username that is not safe to pass as an argument.
func ValidateUsername(username string) error {
	if !safeUsername.MatchString(username) {
		return fmt.Errorf("invalid username %q", username)
	}
	return nil
}

// EnsureGroup returns the group id, creating the group when it does not exist.
// Existing groups are left alone; the chart and the directory may both race to
// create the same group on a fresh install.
func (d *Directory) EnsureGroup(name string) (int, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, fmt.Errorf("group name is required")
	}
	base, token, err := d.auth()
	if err != nil {
		return 0, err
	}
	if id := d.groupID(base, token, name); id != 0 {
		return id, nil
	}
	var out struct {
		CreateGroup struct {
			ID int `json:"id"`
		} `json:"createGroup"`
	}
	if err := d.gql(base, token, `mutation($n:String!){createGroup(name:$n){id}}`,
		map[string]any{"n": name}, &out); err != nil {
		// Another writer may have created it between the lookup and the mutation.
		if id := d.groupID(base, token, name); id != 0 {
			return id, nil
		}
		return 0, fmt.Errorf("creating the group %q: %w", name, err)
	}
	return out.CreateGroup.ID, nil
}

// AddUserToGroup adds an existing account to a group. It is idempotent at the
// call site by design: the API checks membership first, and LLDAP also tolerates
// a repeated add.
func (d *Directory) AddUserToGroup(username, group string) error {
	if err := ValidateUsername(username); err != nil {
		return err
	}
	gid, err := d.EnsureGroup(group)
	if err != nil {
		return err
	}
	base, token, err := d.auth()
	if err != nil {
		return err
	}
	var out struct {
		AddUserToGroup struct {
			OK bool `json:"ok"`
		} `json:"addUserToGroup"`
	}
	if err := d.gql(base, token, `mutation($u:String!,$g:Int!){addUserToGroup(userId:$u,groupId:$g){ok}}`,
		map[string]any{"u": username, "g": gid}, &out); err != nil {
		// The mutation is not idempotent in LLDAP; "Stop requiring" and the
		// reconcile can both reach an already-enforced user.
		msg := strings.ToLower(err.Error())
		if (strings.Contains(msg, "already") || strings.Contains(msg, "unique constraint")) &&
			strings.Contains(msg, "member") {
			return nil
		}
		return fmt.Errorf("adding %q to %q: %w", username, group, err)
	}
	return nil
}

// RemoveUserFromGroup removes an account from a group. A missing membership is
// not an error: the caller is trying to reach an end state.
func (d *Directory) RemoveUserFromGroup(username, group string) error {
	if err := ValidateUsername(username); err != nil {
		return err
	}
	base, token, err := d.auth()
	if err != nil {
		return err
	}
	gid := d.groupID(base, token, group)
	if gid == 0 {
		return nil
	}
	var out struct {
		RemoveUserFromGroup struct {
			OK bool `json:"ok"`
		} `json:"removeUserFromGroup"`
	}
	if err := d.gql(base, token, `mutation($u:String!,$g:Int!){removeUserFromGroup(userId:$u,groupId:$g){ok}}`,
		map[string]any{"u": username, "g": gid}, &out); err != nil {
		// Removing a person who is not in the group is the desired end state.
		if strings.Contains(strings.ToLower(err.Error()), "no such membership") {
			return nil
		}
		return fmt.Errorf("removing %q from %q: %w", username, group, err)
	}
	return nil
}

// GroupMembers returns the usernames currently in a group.
func (d *Directory) GroupMembers(group string) (map[string]bool, error) {
	members := map[string]bool{}
	base, token, err := d.auth()
	if err != nil {
		return nil, err
	}
	var out struct {
		Users []struct {
			ID     string `json:"id"`
			Groups []struct {
				Name string `json:"displayName"`
			} `json:"groups"`
		} `json:"users"`
	}
	if err := d.gql(base, token, `{users{id groups{displayName}}}`, nil, &out); err != nil {
		return nil, err
	}
	for _, u := range out.Users {
		for _, g := range u.Groups {
			if g.Name == group {
				members[u.ID] = true
				break
			}
		}
	}
	return members, nil
}
