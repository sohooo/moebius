package recheck

import (
	"fmt"
	"github.com/sohooo/moebius/internal/cli"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDispatch(t *testing.T) {
	for _, tc := range []struct {
		action, status string
		posts          int
		fail           bool
	}{
		{"unapproved", "success", 1, false}, {"approval", "failed", 1, false}, {"approved", "pending", 0, false},
		{"update", "success", 0, false}, {"retarget", "success", 1, false}, {"reopen", "success", 1, false}, {"unapproval", "forbidden", 0, true}, {"foreign", "success", 0, true},
		{"push", "success", 1, false}, {"same", "success", 0, false}, {"stale", "success", 0, true},
	} {
		t.Run(tc.action, func(t *testing.T) {
			posts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("PRIVATE-TOKEN") != "fixture" {
					t.Error("wrong credential")
				}
				switch r.URL.Path {
				case "/projects/1/repository/files/owners.yaml":
					id := r.URL.Query().Get("ref")
					if tc.action == "same" {
						id = "same"
					}
					fmt.Fprintf(w, `{"blob_id":%q,"execute_filemode":false}`, id)
				case "/projects/1/merge_requests":
					fmt.Fprint(w, `[{"iid":2}]`)
				case "/projects/1/merge_requests/2":
					sha := "head"
					if tc.action == "stale" {
						sha = "old"
					}
					fmt.Fprintf(w, `{"iid":2,"state":"opened","source_project_id":1,"target_project_id":1,"target_branch":"main","sha":"head","head_pipeline":{"id":3,"sha":%q,"source":"merge_request_event"}}`, sha)
				case "/projects/1/pipelines/3/jobs":
					if tc.status == "forbidden" {
						http.Error(w, "denied", 403)
						return
					}
					fmt.Fprintf(w, `[{"id":99,"name":"helm"},{"id":4,"name":"gate","status":%q,"pipeline":{"project_id":1,"id":3,"sha":"head"}}]`, tc.status)
				case "/projects/1/jobs/4/retry":
					if r.Method != "POST" {
						t.Error("wrong method")
					}
					posts++
					fmt.Fprint(w, `{"id":5,"name":"gate","status":"pending","pipeline":{"project_id":1,"id":3,"sha":"head"}}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer server.Close()
			f := t.TempDir() + "/event"
			body := fmt.Sprintf(`{"object_kind":"merge_request","project":{"id":1},"object_attributes":{"target_project_id":1,"iid":2,"action":%q}}`, tc.action)
			if tc.action == "retarget" {
				body = strings.Replace(body, `"action":"retarget"`, `"action":"update"`, 1)
				body = strings.Replace(body, `"project"`, `"changes":{"target_branch":{"current":"main"}},"project"`, 1)
			}
			if tc.action == "foreign" {
				body = strings.Replace(body, `"id":1`, `"id":8`, 1)
			}
			if tc.action == "stale" {
				body = strings.Replace(body, "stale", "approved", 1)
			}
			if tc.action == "push" || tc.action == "same" {
				body = fmt.Sprintf(`{"object_kind":"push","project":{"id":1},"ref":"main","before":%q,"after":%q}`, strings.Repeat("a", 40), strings.Repeat("b", 40))
			}
			if err := os.WriteFile(f, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GITLAB_API_TOKEN", "fixture")
			err := Run(t.Context(), cli.Options{ProjectID: "1", BaseRef: "main", Job: "gate", Event: f, GitLabBaseURL: server.URL}, io.Discard)
			if (err != nil) != tc.fail || posts != tc.posts {
				t.Fatalf("posts=%d error=%v", posts, err)
			}
		})
	}
}
