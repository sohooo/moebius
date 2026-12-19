package authorize

import (
	"github.com/sohooo/moebius/internal/gitlab"
	"strings"
	"testing"
	"time"
)

const example = `version: 1
admins: [platform]
scopes:
- name: broad
  paths: ["**"]
  owners: [paul]
- name: special
  paths: ["clusters/*/overrides/**/app?.yaml"]
  owners: [ops/team, ringo]
`

func TestPolicy(t *testing.T) {
	p, err := Parse([]byte(example))
	if err != nil {
		t.Fatal(err)
	}
	paul := Actor{ID: 1, Username: "paul"}
	owner := Actor{ID: 2, Username: "alice", Groups: []string{"ops/team"}}
	admin := Actor{ID: 3, Username: "ops", Groups: []string{"platform"}}
	for _, tc := range []struct {
		file string
		who  Actor
		want string
	}{
		{"clusters/a/overrides/app1.yaml", Actor{}, "pending"},
		{"clusters/a/overrides/x/y/app1.yaml", owner, "approved"},
		{"clusters/a/overrides/app10.yaml", owner, "author"},
		{"clusters/a/b/overrides/app1.yaml", Actor{}, "author"},
		{"owners.yaml", owner, "pending"},
		{"owners.yaml", admin, "admin_override"},
	} {
		var approvals []Actor
		if tc.who.ID != 0 {
			approvals = append(approvals, tc.who)
		}
		r, err := p.evaluate([]string{tc.file}, paul, approvals)
		if err != nil || len(r) != 1 || r[0].Reason != tc.want {
			t.Errorf("%+v => %v %v", tc, r, err)
		}
	}
	p.Scopes = p.Scopes[1:]
	r, _ := p.evaluate([]string{"unknown", "clusters/b/overrides/app1.yaml"}, owner, nil)
	if len(r) != 2 || r[0].Reason != "pending" || r[1].Reason != "author" {
		t.Fatal(r)
	}
	r, _ = p.evaluate([]string{"unknown", "owners.yaml"}, admin, nil)
	if len(r) != 1 || r[0].Reason != "admin_override" {
		t.Fatal(r)
	}
}
func TestInvalidPolicy(t *testing.T) {
	for _, pair := range [][2]string{{"version: 1", "version: 2"}, {"admins: [platform]", "admins: []"}, {"[paul]", "[123]"}, {"[paul]", "[true]"}, {"special", "broad"}, {"paths:", "unknown:"}, {"**", "../secret"}, {"**", "x**"}, {"**", "!directory"}, {"**", "/abs"}, {"version: 1", "version: 1\nversion: 1"}, {"[paul]", "[]"}} {
		if _, err := Parse([]byte(strings.Replace(example, pair[0], pair[1], 1))); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}
func FuzzMatch(f *testing.F) {
	f.Add("clusters/**/x", "clusters/a/b/x")
	f.Fuzz(func(t *testing.T, g, file string) {
		if len(g)+len(file) > 2000 {
			return
		}
		if match(g, file) && !strings.ContainsAny(g, "*?[]\\") && g != file {
			t.Fatal("literal mismatch")
		}
	})
}
func TestFresh(t *testing.T) {
	m := gitlab.MergeRequest{SHA: "abc", Author: gitlab.User{ID: 1}}
	now := time.Now()
	v := []gitlab.Version{{ID: 1, Head: m.SHA, Created: now}}
	ap := gitlab.Approvals{}
	for i, delta := range []time.Duration{1, -1, 0, 1} {
		ap.Users = append(ap.Users, gitlab.Approval{User: gitlab.User{ID: i + 1, State: "active"}, At: now.Add(delta)})
	}
	ap.Users = append(ap.Users, ap.Users[3])
	users, err := fresh(m, v, ap)
	if err != nil || len(users) != 1 || users[0].ID != 4 {
		t.Fatal(users, err)
	}
	v[0].Head = "stale"
	if _, err = fresh(m, v, ap); err == nil {
		t.Fatal("accepted stale revision")
	}
}
func TestDescription(t *testing.T) {
	old := "Reviewer notes\n<!-- mobius:mr-diff:start -->\nreport\n<!-- mobius:mr-diff:end -->"
	d := Decision{Decision: "pending", Scopes: []Result{{Scope: "prod", Reason: "pending"}}}
	first, err := d.description(old)
	if err != nil || !strings.Contains(strings.Split(first, "\n")[1], "prod") {
		t.Fatal(first, err)
	}
	d.Scopes[0].Reason = "approved"
	d.Decision = "allowed"
	next, err := d.description(first)
	if err != nil || !strings.HasSuffix(next, old) || strings.Count(next, start) != 1 || strings.Contains(next, "pending") {
		t.Fatal(next, err)
	}
	if _, err = d.description(start + old); err == nil {
		t.Fatal("corrupt markers accepted")
	}
}

func TestGlobstarBoundary(t *testing.T) {
	for _, tc := range []struct {
		pattern, file string
		want          bool
	}{
		{"clusters/a/**", "clusters/a", false},
		{"clusters/a/**", "clusters/a/file", true},
		{"clusters/a/**", "clusters/a/b/file", true},
		{"clusters/**/file", "clusters/file", true},
		{"**", "file", true},
	} {
		if match(tc.pattern, tc.file) != tc.want {
			t.Errorf("%q against %q", tc.pattern, tc.file)
		}
	}
}
