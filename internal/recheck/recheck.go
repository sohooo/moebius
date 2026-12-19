// Package recheck dispatches trusted CI retries from untrusted webhook hints.
package recheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sohooo/moebius/internal/cli"
	"github.com/sohooo/moebius/internal/gitlab"
)

type Event struct {
	Changes struct {
		TargetBranch json.RawMessage `json:"target_branch"`
	}
	Kind    string `json:"object_kind"`
	Project struct{ ID int }
	Attr    struct {
		Action     string
		ActionedAt string `json:"actioned_at"`
		IID        int
		Target     int `json:"target_project_id"`
	} `json:"object_attributes"`
	Ref, Before, After string
}
type dispatch struct {
	ctx     context.Context
	c       *gitlab.Client
	o       cli.Options
	project int
	root    string
	out     io.Writer
}

func Run(ctx context.Context, o cli.Options, out io.Writer) error {
	id, err := strconv.Atoi(o.ProjectID)
	if err != nil || id <= 0 || strconv.Itoa(id) != o.ProjectID {
		return errors.New("invalid project ID")
	}
	c, err := gitlab.New(o.GitLabBaseURL, os.Getenv("GITLAB_API_TOKEN"), gitlab.TokenKindPrivate)
	if err != nil {
		return err
	}
	f, err := os.Open(o.Event)
	if err != nil {
		return err
	}
	defer f.Close()
	const maxSize = 8 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil || len(data) > maxSize {
		return errors.New("cannot read webhook or payload too large")
	}
	var e Event
	if json.Unmarshal(data, &e) != nil || e.Project.ID != id {
		return errors.New("invalid payload or unexpected source project")
	}
	d := dispatch{ctx, c, o, id, "/projects/" + o.ProjectID, out}
	switch e.Kind {
	case "merge_request":
		switch e.Attr.Action {
		case "update", "reopen", "approval", "approved", "unapproval", "unapproved":
			if e.Attr.Action == "update" && len(e.Changes.TargetBranch) == 0 {
				return nil
			}
			if e.Attr.IID <= 0 || e.Attr.Target != id {
				return errors.New("invalid MR event")
			}
			var when time.Time
			// A timestamp must never suppress a withdrawal or retargeting check.
			if e.Attr.Action == "approved" || e.Attr.Action == "approval" {
				when, _ = time.Parse(time.RFC3339Nano, e.Attr.ActionedAt)
			}
			return d.retry(e.Attr.IID, e.Attr.Action, when)
		}
	case "push":
		// The trigger endpoint can replace the webhook ref with the dispatcher's
		// bare ref. Filter pushes at the hook and re-evaluate against live data.
		if strings.HasPrefix(e.Ref, "refs/") && e.Ref != "refs/heads/"+o.BaseRef {
			return nil
		}
		if d.unchanged(e) {
			return nil
		}
		mrs, err := gitlab.Pages[gitlab.MergeRequest](ctx, c, d.root+"/merge_requests?state=opened&target_branch="+url.QueryEscape(o.BaseRef))
		if err != nil {
			return err
		}
		var failures []error
		for _, m := range mrs {
			if err := d.retry(m.IID, "policy", time.Time{}); err != nil {
				failures = append(failures, fmt.Errorf("!%d: %w", m.IID, err))
			}
		}
		return errors.Join(failures...)
	}
	return nil
}
func (d dispatch) unchanged(e Event) bool {
	type blob struct {
		ID   string `json:"blob_id"`
		Mode bool   `json:"execute_filemode"`
	}
	get := func(ref string) string {
		if len(ref) != 40 {
			return ""
		}
		v, err := gitlab.Get[blob](d.ctx, d.c, d.root+"/repository/files/owners.yaml?ref="+url.QueryEscape(ref))
		if err != nil {
			return ""
		}
		if v.Mode {
			return ""
		}
		return v.ID
	}
	before := get(e.Before)
	return before != "" && before == get(e.After)
}
func (d dispatch) retry(iid int, action string, when time.Time) error {
	path := gitlab.MRPath(d.o.ProjectID, iid)
	previous := 0
	previousPipeline := 0
	var backoff time.Duration
	for attempt := 0; attempt < 7; attempt++ {
		if attempt > 0 {
			select {
			case <-d.ctx.Done():
				return d.ctx.Err()
			case <-time.After(max(backoff, time.Second<<min(attempt-1, 3))):
			}
			backoff = 0
		}
		m, err := gitlab.Get[gitlab.MergeRequest](d.ctx, d.c, path)
		if err != nil {
			return err
		}
		if m.State == "merged" || m.State == "closed" || (m.TargetBranch != "" && m.TargetBranch != d.o.BaseRef) {
			return nil
		}
		if !m.Current(d.project, iid, d.o.BaseRef) {
			return errors.New("unexpected MR or pipeline")
		}
		jobsPath := fmt.Sprintf("%s/pipelines/%d/jobs", d.root, m.Head.ID)
		jobs, err := gitlab.Pages[gitlab.Job](d.ctx, d.c, jobsPath)
		if err != nil {
			return err
		}
		var job gitlab.Job
		for _, j := range jobs {
			if j.Name == d.o.Job && j.ID > job.ID {
				job = j
			}
		}
		if job.ID == 0 || job.Archived {
			pipe, err := gitlab.Post[gitlab.Pipeline](d.ctx, d.c, path+"/pipelines")
			if err != nil {
				return err
			}
			if pipe.Project != d.project || pipe.SHA != m.SHA || pipe.ID <= 0 || pipe.ID == m.Head.ID || pipe.Source != "merge_request_event" {
				return errors.New("unexpected replacement pipeline")
			}
			replacement, err := gitlab.Pages[gitlab.Job](d.ctx, d.c, fmt.Sprintf("%s/pipelines/%d/jobs", d.root, pipe.ID))
			if err != nil {
				return err
			}
			for _, j := range replacement {
				if j.Name == d.o.Job && j.ID > 0 && validAttempt(j, d.project, pipe) {
					return d.confirmHead(path, iid, pipe)
				}
			}
			return errors.New("missing required job in replacement pipeline")
		}
		if job.Pipeline.Project != d.project || job.Pipeline.ID != m.Head.ID || job.Pipeline.SHA != m.SHA || job.AllowFailure {
			return errors.New("job pipeline mismatch")
		}
		if previous > 0 && previousPipeline == m.Head.ID && job.ID > previous && (job.Status == "running" || job.Status == "pending" || job.Status == "failed" || job.Status == "success") {
			return d.confirmHead(path, iid, m.Head)
		}
		// Only coalesce a delivery when a newer job already covered it.
		if action != "unapproved" && action != "unapproval" && !when.IsZero() && job.Created.After(when) && (job.Status == "failed" || job.Status == "success") {
			return d.confirmHead(path, iid, m.Head)
		}
		switch job.Status {
		case "success", "failed", "canceled":
			next, err := gitlab.Post[gitlab.Job](d.ctx, d.c, fmt.Sprintf("%s/jobs/%d/retry", d.root, job.ID))
			if err != nil {
				var api *gitlab.APIError
				if errors.As(err, &api) && api.StatusCode < 500 && api.StatusCode != 409 && api.StatusCode != 429 {
					return err
				}
				if api != nil && api.StatusCode == 429 {
					seconds, parseErr := strconv.Atoi(api.RetryAfter)
					if parseErr != nil || seconds > 30 || seconds < 0 {
						return err
					}
					backoff = time.Duration(seconds) * time.Second
				}
				previous = job.ID
				previousPipeline = m.Head.ID
				continue
			}
			if next.ID <= job.ID || next.Name != job.Name || !validAttempt(next, d.project, m.Head) {
				return errors.New("invalid retry response")
			}
			fmt.Fprintf(d.out, "%s pipeline=%d retry=%d->%d\n", action, m.Head.ID, job.ID, next.ID)
			if err := d.confirmHead(path, iid, m.Head); err != nil {
				if errors.Is(err, errSuperseded) {
					continue
				}
				return err
			}
			return nil
		case "created", "pending", "preparing", "waiting_for_resource":
			return d.confirmHead(path, iid, m.Head)
		case "running", "canceling":
			continue
		default:
			return fmt.Errorf("unexpected gate status %q", job.Status)
		}
	}
	return errors.New("could not confirm authorization retry within retry budget")
}

func validAttempt(j gitlab.Job, project int, pipeline gitlab.Pipeline) bool {
	if j.Archived || j.AllowFailure || j.Pipeline.Project != project || j.Pipeline.ID != pipeline.ID || j.Pipeline.SHA != pipeline.SHA {
		return false
	}
	switch j.Status {
	case "created", "pending", "preparing", "waiting_for_resource", "running", "success", "failed":
		return true
	}
	return false
}

var errSuperseded = errors.New("MR pipeline changed during recheck")

func (d dispatch) confirmHead(path string, iid int, pipe gitlab.Pipeline) error {
	m, err := gitlab.Get[gitlab.MergeRequest](d.ctx, d.c, path)
	if err != nil {
		return err
	}
	if m.State == "merged" || m.State == "closed" {
		return nil
	}
	if !m.Current(d.project, iid, d.o.BaseRef) || m.Head.ID != pipe.ID || m.SHA != pipe.SHA {
		return errSuperseded
	}
	return nil
}
