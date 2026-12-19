package authorize

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/sohooo/moebius/internal/cli"
	"github.com/sohooo/moebius/internal/gitlab"
	"github.com/sohooo/moebius/internal/gitrepo"
)

type Decision struct {
	Version                         int    `json:"version"`
	Decision                        string `json:"decision"`
	Project, MR, Pipeline, Job      int
	SHA, Target, Base, PolicyDigest string
	JobURL                          string
	Evaluated                       time.Time
	Author                          Actor
	Approvers                       []Actor
	Scopes                          []Result
	Changes                         []string
}

type service struct {
	ctx        context.Context
	client     *gitlab.Client
	opts       cli.Options
	path       string
	decision   Decision
	revision   *gitlab.Version
	approvals  gitlab.Approvals
	identities directory
}

func Run(ctx context.Context, o cli.Options, out io.Writer) error {
	c, err := gitlab.New(o.GitLabBaseURL, os.Getenv("GITLAB_API_TOKEN"), gitlab.TokenKindPrivate)
	if err != nil {
		return err
	}
	if o.CheckPolicy {
		data, err := os.ReadFile("owners.yaml")
		if err != nil {
			return err
		}
		p, err := Parse(data)
		if err != nil {
			return err
		}
		d := directory{}
		if err = d.resolve(ctx, c, p); err != nil {
			return err
		}
		for _, n := range p.names() {
			if d[n] < 0 {
				fmt.Fprintf(out, "%s user %d\n", n, -d[n])
			} else {
				fmt.Fprintf(out, "%s group %d\n", n, d[n])
			}
		}
		return nil
	}
	project := positiveID(o.ProjectID)
	iid := positiveID(os.Getenv("CI_MERGE_REQUEST_IID"))
	pipeline := positiveID(os.Getenv("CI_PIPELINE_ID"))
	job := positiveID(os.Getenv("CI_JOB_ID"))
	if project <= 0 || iid <= 0 || pipeline <= 0 || job <= 0 || o.ProjectID != os.Getenv("CI_PROJECT_ID") || os.Getenv("CI_PIPELINE_SOURCE") != "merge_request_event" || os.Getenv("CI_MERGE_REQUEST_EVENT_TYPE") != "detached" {
		return errors.New("expected same-project detached MR pipeline")
	}
	s := service{ctx: ctx, client: c, opts: o, path: gitlab.MRPath(o.ProjectID, iid), decision: Decision{Version: 1, Decision: "error", Project: project, MR: iid, Pipeline: pipeline, Job: job, SHA: os.Getenv("CI_COMMIT_SHA"), Evaluated: time.Now().UTC()}}
	d := &s.decision
	if err = s.verifyJob(); err != nil {
		return err
	}
	err = s.evaluate()
	if err != nil {
		d.Decision = "error"
	}
	if o.Publish {
		if e := s.publish(); e != nil {
			err = errors.Join(err, e)
			d.Decision = "error"
		}
	}
	if err == nil && d.Decision == "allowed" {
		err = s.confirm()
		if err != nil {
			d.Decision = "error"
			if o.Publish {
				err = errors.Join(err, s.publish())
			}
		}
	}
	fmt.Fprintln(out, d.summary())
	if o.OutputDir != "" {
		if e := writeDecision(o.OutputDir, d); e != nil {
			return errors.Join(err, e)
		}
	}
	if err != nil {
		return err
	}
	if d.Decision != "allowed" {
		return errors.New("owner approval required for this revision")
	}
	return nil
}

func writeDecision(dir string, d *Decision) error {
	if !filepath.IsLocal(dir) || filepath.Clean(dir) != dir {
		return errors.New("expected a clean relative artifact directory")
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer root.Close()
	path := "."
	for _, part := range strings.Split(dir, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return errors.New("unsafe artifact directory")
		}
		path = filepath.Join(path, part)
		if err = root.Mkdir(path, 0755); err != nil && !os.IsExist(err) {
			return err
		}
		info, err := root.Lstat(path)
		if err != nil || !info.IsDir() {
			return errors.New("artifact path must contain only directories")
		}
	}
	tmp := filepath.Join(dir, ".authorization-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err = errors.Join(enc.Encode(d), f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, filepath.Join(dir, "authorization.json"))
}

func positiveID(raw string) int {
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 || strconv.Itoa(id) != raw {
		return 0
	}
	return id
}

// Bind CI variables to the running job before reading or publishing any decision.
func (s *service) verifyJob() error {
	c, err := gitlab.New(s.opts.GitLabBaseURL, os.Getenv("CI_JOB_TOKEN"), gitlab.TokenKindJob)
	if err != nil {
		return err
	}
	job, err := gitlab.Get[gitlab.Job](s.ctx, c, "/job")
	if err != nil {
		return err
	}
	d := s.decision
	if job.ID != d.Job || job.Status != "running" || job.AllowFailure || job.Pipeline.ID != d.Pipeline || job.Pipeline.Project != d.Project || job.Pipeline.SHA != d.SHA {
		return errors.New("expected a required running job for this project, pipeline and SHA")
	}
	s.decision.JobURL = job.WebURL
	return nil
}

func (s *service) current() (gitlab.MergeRequest, error) {
	m, err := gitlab.Get[gitlab.MergeRequest](s.ctx, s.client, s.path)
	if err != nil {
		return m, err
	}
	d := s.decision
	if !m.Current(d.Project, d.MR, s.opts.BaseRef) || m.Head.ID != d.Pipeline || m.SHA != d.SHA || m.Refs.Head != d.SHA || len(d.SHA) != 40 || (d.Base != "" && d.Base != m.Refs.Base) {
		return m, errors.New("stale or unexpected MR pipeline")
	}
	return m, nil
}
func (s *service) target() (string, error) {
	b, err := gitlab.Get[gitlab.Branch](s.ctx, s.client, "/projects/"+s.opts.ProjectID+"/repository/branches/"+url.PathEscape(s.opts.BaseRef))
	if err != nil {
		return "", err
	}
	if !b.Protected || len(b.Commit.ID) != 40 {
		return "", errors.New("expected protected target")
	}
	return b.Commit.ID, nil
}
func (s *service) evaluate() error {
	ctx, c, d := s.ctx, s.client, &s.decision
	m, err := s.current()
	if err != nil {
		return err
	}
	d.Target, err = s.target()
	if err != nil {
		return err
	}
	repo, err := gitrepo.Open(".")
	if err != nil {
		return err
	}
	snap, err := repo.Ownership(ctx, s.opts.BaseRef, d.Target, d.SHA)
	if err != nil {
		return err
	}
	d.Base = snap.Base
	if d.Base != m.Refs.Base {
		return errors.New("merge base changed; refresh the MR revision")
	}
	d.PolicyDigest = fmt.Sprintf("%x", sha256.Sum256(snap.Policy))
	p, err := Parse(snap.Policy)
	if err != nil {
		return fmt.Errorf("target policy: %w", err)
	}
	dir := directory{}
	s.identities = dir
	if err = dir.resolve(ctx, c, p); err != nil {
		return err
	}
	if snap.Proposed != nil {
		next, err := Parse(snap.Proposed)
		if err != nil {
			return fmt.Errorf("proposed policy: %w", err)
		}
		if err = maps.Clone(dir).resolve(ctx, c, next); err != nil {
			return err
		}
		d.Changes = policyChanges(p, next)
	}
	d.Author, err = dir.actor(ctx, c, m.Author)
	if err != nil {
		return err
	}
	d.Scopes, err = p.evaluate(snap.Paths, d.Author, nil)
	if err != nil {
		return err
	}
	if d.pending() > 0 {
		versions, err := gitlab.Get[[]gitlab.Version](ctx, c, s.path+"/versions?per_page=1")
		if err != nil {
			return err
		}
		ap, err := gitlab.Get[gitlab.Approvals](ctx, c, s.path+"/approvals")
		if err != nil {
			return err
		}
		users, err := fresh(m, versions, ap)
		if err != nil {
			return err
		}
		for _, u := range users {
			actor, err := dir.actor(ctx, c, u)
			if err != nil {
				return err
			}
			d.Approvers = append(d.Approvers, actor)
		}
		d.Scopes, err = p.evaluate(snap.Paths, d.Author, d.Approvers)
		if err != nil {
			return err
		}
		s.revision = &versions[0]
		s.approvals = ap
	}
	if err = s.checkSnapshot(); err != nil {
		return err
	}
	d.Decision = "allowed"
	if d.pending() != 0 {
		d.Decision = "pending"
	}
	return nil
}

// A retry can spend time publishing. Revalidate grants after those writes.
func (s *service) confirm() error {
	d := s.decision
	m, err := s.current()
	if err != nil {
		return err
	}
	if m.Author.ID != d.Author.ID || m.Author.Username != d.Author.Username || m.Author.State != "active" {
		return errors.New("MR author changed")
	}
	for _, actor := range append([]Actor{d.Author}, d.Approvers...) {
		current, err := s.identities.actor(s.ctx, s.client, gitlab.User{ID: actor.ID, Username: actor.Username, State: "active"})
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, actor) {
			return errors.New("membership changed during authorization")
		}
	}
	return s.checkSnapshot()
}

func (s *service) checkSnapshot() error {
	if s.revision != nil {
		versions, err := gitlab.Get[[]gitlab.Version](s.ctx, s.client, s.path+"/versions?per_page=1")
		if err != nil {
			return err
		}
		if len(versions) != 1 || versions[0] != *s.revision {
			return errors.New("MR revision changed during evaluation")
		}
	}
	if _, err := s.current(); err != nil {
		return err
	}
	tip, err := s.target()
	if err != nil {
		return err
	}
	if tip != s.decision.Target {
		return errors.New("target moved during evaluation")
	}
	if s.revision != nil {
		now, err := gitlab.Get[gitlab.Approvals](s.ctx, s.client, s.path+"/approvals")
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(now, s.approvals) {
			return errors.New("approvals changed during evaluation")
		}
	}
	return nil
}

func policyChanges(old, next Policy) []string {
	changes := []string{"Proposed owners.yaml validated"}
	if !reflect.DeepEqual(old.Admins, next.Admins) {
		changes = append(changes, fmt.Sprintf("Admins %v → %v", old.Admins, next.Admins))
	}
	for i, s := range next.Scopes {
		if i >= len(old.Scopes) || !reflect.DeepEqual(s, old.Scopes[i]) {
			changes = append(changes, fmt.Sprintf("Rule %d now %s %v", i+1, s.Name, s.Owners))
		}
	}
	for _, prev := range old.Scopes {
		found := false
		for _, cur := range next.Scopes {
			if cur.Name == prev.Name {
				found = true
				break
			}
		}
		if !found {
			changes = append(changes, "Removed "+prev.Name)
		}
	}
	return changes
}
