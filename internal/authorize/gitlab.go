package authorize

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/sohooo/moebius/internal/gitlab"
)

type directory map[string]int // positive group ID or negative user ID

func missing(err error) bool {
	var e *gitlab.APIError
	return errors.As(err, &e) && e.StatusCode == 404
}
func (d directory) resolve(ctx context.Context, c *gitlab.Client, p Policy) error {
	for _, n := range p.names() {
		if d[n] != 0 {
			continue
		}
		users, err := gitlab.Get[[]gitlab.User](ctx, c, "/users?username="+url.QueryEscape(n))
		if err != nil {
			return err
		}
		group, err := gitlab.Get[gitlab.Group](ctx, c, "/groups/"+url.PathEscape(n)+"?with_projects=false")
		if err != nil && !missing(err) {
			return err
		}
		switch {
		case len(users) == 1 && users[0].Username == n && users[0].State == "active" && users[0].ID > 0 && missing(err):
			d[n] = -users[0].ID
		case users != nil && len(users) == 0 && group.Path == n && group.ID > 0:
			d[n] = group.ID
		default:
			return fmt.Errorf("unresolved or ambiguous owner %q", n)
		}
	}
	return nil
}
func (d directory) actor(ctx context.Context, c *gitlab.Client, u gitlab.User) (Actor, error) {
	a := Actor{ID: u.ID, Username: u.Username}
	if u.ID <= 0 || !handle.MatchString(u.Username) || u.State != "active" {
		return a, errors.New("invalid or inactive actor")
	}
	if id := d[u.Username]; id != 0 && id != -u.ID {
		return a, errors.New("identity changed")
	}
	for name, id := range d {
		if id < 0 {
			continue
		}
		m, err := gitlab.Get[gitlab.Member](ctx, c, fmt.Sprintf("/groups/%d/members/all/%d", id, u.ID))
		if missing(err) {
			continue
		}
		if err != nil {
			return a, err
		}
		if m.ID != u.ID {
			return a, errors.New("inconsistent group member")
		}
		if m.Expires != "" {
			end, err := time.Parse(time.DateOnly, m.Expires)
			if err != nil {
				return a, err
			}
			if !time.Now().Before(end) {
				continue
			}
		}
		if m.State == "active" && (m.Membership == "" || m.Membership == "active") {
			a.Groups = append(a.Groups, name)
		}
	}
	slices.Sort(a.Groups)
	return a, nil
}

func fresh(m gitlab.MergeRequest, v []gitlab.Version, ap gitlab.Approvals) ([]gitlab.User, error) {
	if len(v) != 1 || v[0].ID <= 0 || v[0].Head != m.SHA || v[0].Base != m.Refs.Base || v[0].Created.IsZero() || ap.Users == nil {
		return nil, errors.New("missing or outdated approval evidence")
	}
	seen := map[int]bool{m.Author.ID: true}
	var users []gitlab.User
	for _, a := range ap.Users {
		if seen[a.User.ID] || a.User.State != "active" {
			continue
		}
		if a.At.IsZero() {
			return nil, errors.New("missing approval timestamp")
		}
		if a.At.After(v[0].Created) {
			users = append(users, a.User)
			seen[a.User.ID] = true
		}
	}
	return users, nil
}
