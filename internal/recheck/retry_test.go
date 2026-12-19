package recheck

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sohooo/moebius/internal/cli"
	"github.com/sohooo/moebius/internal/gitlab"
)

func TestRetryRecovery(t *testing.T) {
	for _, scenario := range []string{"lost response", "active", "missing", "duplicate", "later page", "missing replacement", "withdrawal", "superseded", "optional"} {
		t.Run(scenario, func(t *testing.T) {
			lists, posts, replacementLists := 0, 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/projects/1/merge_requests/2":
					pipeline := 3
					if posts > 0 && (scenario == "missing" || scenario == "superseded") {
						pipeline = 6
					}
					fmt.Fprintf(w, `{"iid":2,"state":"opened","source_project_id":1,"target_project_id":1,"target_branch":"main","sha":"head","head_pipeline":{"id":%d,"sha":"head","source":"merge_request_event"}}`, pipeline)
				case "/projects/1/pipelines/3/jobs":
					lists++
					if strings.HasPrefix(scenario, "missing") {
						fmt.Fprint(w, "[]")
						return
					}
					if scenario == "later page" && r.URL.Query().Get("page") == "1" {
						fmt.Fprint(w, "["+strings.Repeat("{},", 99)+"{}]")
						return
					}
					status := "success"
					if scenario == "active" && lists == 1 {
						status = "running"
					}
					id := 4
					if scenario == "lost response" && posts > 0 {
						id = 5
					}
					fmt.Fprintf(w, `[{"name":"gate","id":%d,"allow_failure":%t,"status":%q,"created_at":"2026-01-02T00:00:00Z","pipeline":{"project_id":1,"id":3,"sha":"head"}}]`, id, scenario == "optional", status)
				case "/projects/1/jobs/4/retry":
					posts++
					if scenario == "lost response" {
						http.Error(w, "upstream timeout", 502)
						return
					}
					fmt.Fprint(w, `{"name":"gate","id":5,"status":"pending","pipeline":{"project_id":1,"id":3,"sha":"head"}}`)
				case "/projects/1/merge_requests/2/pipelines":
					posts++
					fmt.Fprint(w, `{"project_id":1,"id":6,"sha":"head","source":"merge_request_event"}`)
				case "/projects/1/pipelines/6/jobs":
					replacementLists++
					if scenario == "missing replacement" {
						fmt.Fprint(w, "[]")
						return
					}
					fmt.Fprint(w, `[{"name":"gate","id":9,"status":"pending","pipeline":{"project_id":1,"id":6,"sha":"head"}}]`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			c, _ := gitlab.New(srv.URL, "token", gitlab.TokenKindPrivate)
			d := dispatch{ctx: t.Context(), c: c, o: cli.Options{ProjectID: "1", BaseRef: "main", Job: "gate"}, project: 1, root: "/projects/1", out: io.Discard}
			var when time.Time
			want := 1
			action := "unapproved"
			if scenario == "duplicate" || scenario == "withdrawal" {
				when = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
				if scenario == "duplicate" {
					want = 0
					action = "approved"
				}
			}
			if scenario == "optional" {
				want = 0
			}
			err := d.retry(2, action, when)
			if scenario == "superseded" && replacementLists != 1 {
				t.Error("did not inspect new pipeline")
			}
			if (err != nil) != (scenario == "missing replacement" || scenario == "optional") || posts != want {
				t.Fatal(err, posts)
			}
		})
	}
}

func TestReplacementAttempt(t *testing.T) {
	pipe := gitlab.Pipeline{Project: 1, ID: 3, SHA: "head"}
	good := gitlab.Job{ID: 5, Pipeline: pipe, Status: "pending"}
	if !validAttempt(good, 1, pipe) {
		t.Fatal("rejected current attempt")
	}
	for _, change := range []func(*gitlab.Job){
		func(j *gitlab.Job) { j.Pipeline.Project++ },
		func(j *gitlab.Job) { j.Pipeline.ID++ },
		func(j *gitlab.Job) { j.Pipeline.SHA = "old" },
		func(j *gitlab.Job) { j.Status = "skipped" },
		func(j *gitlab.Job) { j.Status = "manual" },
		func(j *gitlab.Job) { j.Status = "canceled" },
		func(j *gitlab.Job) { j.Status = "" },
		func(j *gitlab.Job) { j.AllowFailure = true },
		func(j *gitlab.Job) { j.Archived = true },
	} {
		j := good
		change(&j)
		if validAttempt(j, 1, pipe) {
			t.Errorf("accepted %+v", j)
		}
	}
}
