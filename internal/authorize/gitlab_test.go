package authorize

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sohooo/moebius/internal/cli"
	"github.com/sohooo/moebius/internal/gitlab"
)

func TestDirectory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users":
			switch r.URL.Query().Get("username") {
			case "alice", "ambiguous":
				fmt.Fprintf(w, `[{"id":7,"username":%q,"state":"active"}]`, r.URL.Query().Get("username"))
			default:
				fmt.Fprint(w, "[]")
			}
		case "/groups/ambiguous", "/groups/ops/team":
			fmt.Fprintf(w, `{"id":42,"full_path":%q}`, strings.TrimPrefix(r.URL.Path, "/groups/"))
		case "/groups/42/members/all/7":
			fmt.Fprint(w, `{"id":7,"state":"active"}`)
		case "/groups/42/members/all/8":
			fmt.Fprint(w, `{"id":8,"state":"active","expires_at":"2000-01-01"}`)
		case "/groups/42/members/all/9":
			http.Error(w, "denied", 403)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, _ := gitlab.New(srv.URL, "token", gitlab.TokenKindPrivate)
	dir := directory{}
	for _, bad := range []string{"ambiguous", "unknown"} {
		if err := dir.resolve(t.Context(), c, Policy{Admins: []string{bad}}); err == nil {
			t.Fatalf("resolved %s", bad)
		}
	}
	if err := dir.resolve(t.Context(), c, Policy{Admins: []string{"alice", "ops/team"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id           int
		name         string
		fail, member bool
	}{
		{7, "alice", false, true}, {8, "bob", false, false}, {9, "eve", true, false}, {8, "alice", true, false},
	} {
		a, err := dir.actor(t.Context(), c, gitlab.User{ID: tc.id, Username: tc.name, State: "active"})
		if (err != nil) != tc.fail || (len(a.Groups) > 0) != tc.member {
			t.Fatal(tc, a, err)
		}
	}
}

func TestPublishIgnoresForgedMarker(t *testing.T) {
	sha := strings.Repeat("a", 40)
	updated := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			fmt.Fprint(w, `{"id":9}`)
		case "/projects/1/merge_requests/2/notes":
			fmt.Fprintf(w, `[{"id":1,"author":{"id":8},"body":%q},{"id":2,"author":{"id":9},"body":%q}]`, marker, marker)
		case "/projects/1/merge_requests/2":
			fmt.Fprintf(w, `{"iid":2,"state":"opened","source_project_id":1,"target_project_id":1,"target_branch":"main","sha":%q,"diff_refs":{"head_sha":%q},"head_pipeline":{"id":3,"sha":%q,"source":"merge_request_event"}}`, sha, sha, sha)
		case "/projects/1/merge_requests/2/notes/2":
			updated = r.Method == "PUT"
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected write %s", r.URL.Path)
		}
	}))
	defer server.Close()
	c, _ := gitlab.New(server.URL, "read", gitlab.TokenKindPrivate)
	t.Setenv("MOBIUS_PUBLISH_TOKEN", "publish")
	s := service{ctx: t.Context(), client: c, opts: cli.Options{GitLabBaseURL: server.URL, ProjectID: "1", BaseRef: "main"}, path: "/projects/1/merge_requests/2", decision: Decision{Project: 1, MR: 2, Pipeline: 3, SHA: sha}}
	if err := s.publish(); err != nil || !updated {
		t.Fatal(updated, err)
	}
	updated = false
	s.decision.Pipeline = 2
	if err := s.publish(); err == nil || updated {
		t.Fatal("stale publisher")
	}
}
