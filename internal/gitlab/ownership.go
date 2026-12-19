package gitlab

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type User struct {
	ID              int
	Username, State string
}
type Pipeline struct {
	Project             int `json:"project_id"`
	ID                  int
	SHA, Source, Status string
}
type Job struct {
	AllowFailure bool   `json:"allow_failure"`
	WebURL       string `json:"web_url"`
	Archived     bool
	ID           int
	Name, Status string
	Pipeline     Pipeline
	Created      time.Time `json:"created_at"`
}
type Version struct {
	ID      int
	Head    string    `json:"head_commit_sha"`
	Base    string    `json:"base_commit_sha"`
	Created time.Time `json:"created_at"`
}
type Approval struct {
	User User
	At   time.Time `json:"approved_at"`
}
type Approvals struct {
	Users []Approval `json:"approved_by"`
}
type Branch struct {
	Protected bool
	Commit    struct{ ID string }
}
type Group struct {
	ID   int
	Path string `json:"full_path"`
}
type Member struct {
	ID         int
	State      string
	Expires    string `json:"expires_at"`
	Membership string `json:"membership_state"`
}

func Get[T any](ctx context.Context, c *Client, path string) (T, error) {
	var result T
	err := c.doJSON(ctx, "GET", path, nil, &result, 0)
	return result, err
}
func Post[T any](ctx context.Context, c *Client, path string) (T, error) {
	var result T
	err := c.doJSON(ctx, "POST", path, nil, &result, 0)
	return result, err
}
func Pages[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []T
	for i := 1; i <= 1000; i++ {
		rows, err := Get[[]T](ctx, c, path+sep+"per_page=100&page="+strconv.Itoa(i))
		if err != nil {
			return nil, err
		}
		if rows == nil {
			return nil, fmt.Errorf("missing list from %s", path)
		}
		all = append(all, rows...)
		if len(rows) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("too many pages from %s", path)
}
func MRPath(project string, iid int) string {
	return fmt.Sprintf("/projects/%s/merge_requests/%d", url.PathEscape(project), iid)
}
func (m MergeRequest) Current(project, iid int, branch string) bool {
	return m.IID == iid && m.State == "opened" && m.TargetBranch == branch && m.SourceProject == project && m.TargetProject == project && m.SHA != "" && m.Head.SHA == m.SHA && m.Head.ID > 0 && m.Head.Source == "merge_request_event"
}
