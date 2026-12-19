package authorize

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sohooo/moebius/internal/cli"
	"github.com/sohooo/moebius/internal/gitlab"
)

func TestRunningJob(t *testing.T) {
	t.Setenv("CI_JOB_TOKEN", "fixture")
	for _, bad := range []string{"", "project", "pipeline", "job", "sha", "optional", "finished"} {
		t.Run("job-"+bad, func(t *testing.T) {
			job := gitlab.Job{ID: 4, Status: "running", Pipeline: gitlab.Pipeline{ID: 3, Project: 1, SHA: "head"}}
			switch bad {
			case "project":
				job.Pipeline.Project++
			case "pipeline":
				job.Pipeline.ID++
			case "job":
				job.ID++
			case "sha":
				job.Pipeline.SHA = "other"
			case "optional":
				job.AllowFailure = true
			case "finished":
				job.Status = "success"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/job" || r.Header.Get("JOB-TOKEN") != "fixture" {
					t.Error("wrong endpoint or token")
				}
				json.NewEncoder(w).Encode(job)
			}))
			defer srv.Close()
			s := service{ctx: t.Context(), opts: cli.Options{GitLabBaseURL: srv.URL}, decision: Decision{Project: 1, Pipeline: 3, Job: 4, SHA: "head"}}
			if err := s.verifyJob(); (err != nil) != (bad != "") {
				t.Fatal(err)
			}
		})
	}
	for _, raw := range []string{"-1", "0", "+1", "01", "9999999999999999999999999"} {
		if positiveID(raw) != 0 {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestConfirmAfterPublication(t *testing.T) {
	for _, change := range []string{"none", "withdrawal", "revision", "author", "membership", "target", "pipeline", "base"} {
		t.Run(change, func(t *testing.T) {
			head, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
			revision := gitlab.Version{ID: 1, Head: head, Base: "base"}
			approvals := gitlab.Approvals{Users: []gitlab.Approval{{User: gitlab.User{ID: 9, Username: "george", State: "active"}}}}
			mr := gitlab.MergeRequest{IID: 2, TargetProject: 1, SourceProject: 1, State: "opened", TargetBranch: "main", SHA: head, Head: gitlab.Pipeline{ID: 3, SHA: head, Source: "merge_request_event"}, Author: gitlab.User{ID: 7, Username: "paul", State: "active"}}
			mr.Refs.Head = head
			mr.Refs.Base = "base"
			path := gitlab.MRPath("1", 2)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				enc := json.NewEncoder(w)
				switch r.URL.Path {
				case path:
					m := mr
					switch change {
					case "author":
						m.Author.ID++
					case "pipeline":
						m.Head.ID++
					case "base":
						m.Refs.Base = "other"
					}
					enc.Encode(m)
				case path + "/versions":
					v := revision
					if change == "revision" {
						v.ID++
					}
					enc.Encode([]gitlab.Version{v})
				case path + "/approvals":
					ap := approvals
					if change == "withdrawal" {
						ap.Users = []gitlab.Approval{}
					}
					enc.Encode(ap)
				case "/groups/5/members/all/7":
					http.NotFound(w, r)
				case "/groups/5/members/all/9":
					if change == "membership" {
						http.NotFound(w, r)
						return
					}
					enc.Encode(gitlab.Member{ID: 9, State: "active"})
				case "/projects/1/repository/branches/main":
					branch := gitlab.Branch{Protected: true}
					branch.Commit.ID = tip
					if change == "target" {
						branch.Commit.ID = head
					}
					enc.Encode(branch)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			c, _ := gitlab.New(srv.URL, "token", gitlab.TokenKindPrivate)
			s := service{ctx: t.Context(), client: c, path: path, opts: cli.Options{ProjectID: "1", BaseRef: "main"}, revision: &revision, approvals: approvals, identities: directory{"beatles": 5}, decision: Decision{Project: 1, MR: 2, Pipeline: 3, SHA: head, Target: tip, Base: "base", Author: Actor{ID: 7, Username: "paul"}, Approvers: []Actor{{ID: 9, Username: "george", Groups: []string{"beatles"}}}}}
			if err := s.confirm(); (err != nil) != (change != "none") {
				t.Fatal(err)
			}
		})
	}
}

func TestDecisionOutput(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("out", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("out", "link"); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"../out", ".git/out", "link/sub"} {
		if writeDecision(dir, &Decision{}) == nil {
			t.Errorf("accepted %s", dir)
		}
	}
	if err := os.Symlink("../victim", "out/authorization.json"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := writeDecision("out", &Decision{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat("victim"); !os.IsNotExist(err) {
		t.Fatal("followed output symlink")
	}
}

func TestDescriptionRejectsOverlappingBlock(t *testing.T) {
	if _, err := (Decision{}).description(start + "\n**status**\nreviewer text\n" + end); err == nil {
		t.Fatal("discarded user content")
	}
}

func TestCredentialsStayOnTrustedEndpoint(t *testing.T) {
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected redirect followed")
	}))
	defer dst.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL, http.StatusTemporaryRedirect)
	}))
	defer src.Close()
	for _, kind := range []gitlab.TokenKind{gitlab.TokenKindJob, gitlab.TokenKindPrivate} {
		c, err := gitlab.New(src.URL, "fixture", kind)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gitlab.Get[gitlab.Job](t.Context(), c, "/job"); err == nil {
			t.Error("accepted redirect")
		}
	}
}
