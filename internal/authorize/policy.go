package authorize

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type Policy struct {
	Version int
	Admins  []string
	Scopes  []Scope
}
type Scope struct {
	Name          string
	Paths, Owners []string
}

var handle = regexp.MustCompile("^[a-zA-Z0-9_][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_][a-zA-Z0-9_.-]*)*$")

func Parse(data []byte) (Policy, error) {
	var p Policy
	if len(data) > 1<<20 {
		return p, errors.New("oversized owners.yaml")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return p, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return p, errors.New("expected one YAML document")
	}
	// yaml.v3 otherwise coerces numeric and boolean scalars into strings.
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return p, err
	}
	var walk func(*yaml.Node) error
	walk = func(n *yaml.Node) error {
		if n.Kind == yaml.AliasNode || n.Kind == yaml.ScalarNode && n.ShortTag() != "!!str" {
			return errors.New("expected string in owners.yaml")
		}
		for i, c := range n.Content {
			if n == doc.Content[0] && i%2 == 1 && n.Content[i-1].Value == "version" && c.ShortTag() == "!!int" {
				continue
			}
			if err := walk(c); err != nil {
				return err
			}
		}
		return nil
	}
	if p.Version != 1 || len(p.Admins) == 0 || p.Scopes == nil {
		return p, errors.New("require version 1, admins and scopes")
	}
	if err := walk(&doc); err != nil {
		return p, err
	}
	seen := map[string]bool{}
	for _, s := range p.Scopes {
		if !handle.MatchString(s.Name) || seen[s.Name] || len(s.Paths) == 0 || len(s.Owners) == 0 {
			return p, fmt.Errorf("invalid or duplicate scope %q", s.Name)
		}
		seen[s.Name] = true
		for _, g := range s.Paths {
			if !fs.ValidPath(g) || g == "." || strings.ContainsAny(g, "![]\\\r\n") {
				return p, fmt.Errorf("invalid glob %q", g)
			}
			for _, part := range strings.Split(g, "/") {
				if part != "**" && strings.Contains(part, "**") {
					return p, fmt.Errorf("invalid glob %q", g)
				}
			}
		}
	}
	for _, name := range p.names() {
		if !handle.MatchString(name) {
			return p, fmt.Errorf("invalid identity %q", name)
		}
	}
	return p, nil
}
func (p Policy) names() []string {
	names := slices.Clone(p.Admins)
	for _, s := range p.Scopes {
		names = append(names, s.Owners...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Match path components with a rolling row so repeated ** never backtrack exponentially.
func match(pattern, file string) bool {
	parts := strings.Split(file, "/")
	row := make([]bool, len(parts)+1)
	row[0] = true
	patterns := strings.Split(pattern, "/")
	for index, pat := range patterns {
		if pat == "**" {
			// A trailing slash and globstar require a descendant, not the file at the prefix.
			if index == len(patterns)-1 {
				return slices.Contains(row[:len(parts)], true)
			}
			for i := range parts {
				row[i+1] = row[i+1] || row[i]
			}
			continue
		}
		for i := len(parts) - 1; i >= 0; i-- {
			ok, _ := path.Match(pat, parts[i])
			row[i+1] = row[i] && ok
		}
		row[0] = false
	}
	return row[len(parts)]
}

type Actor struct {
	ID       int
	Username string
	Groups   []string
}
type Result struct {
	Scope           string
	Owners          []string
	Paths           map[string]string
	Reason, By, Via string
}

func (a Actor) owns(names []string) string {
	for _, n := range names {
		if a.Username == n || slices.Contains(a.Groups, n) {
			return n
		}
	}
	return ""
}
func (p Policy) evaluate(files []string, author Actor, approvers []Actor) ([]Result, error) {
	if len(files) == 0 {
		return nil, errors.New("empty change set")
	}
	byScope := map[int]*Result{}
	for _, file := range files {
		if !utf8.ValidString(file) || !fs.ValidPath(file) || file == "." {
			return nil, errors.New("invalid git path")
		}
		idx, rule := -1, "administrator only"
		if file != "owners.yaml" {
			for i, s := range p.Scopes {
				for _, g := range s.Paths {
					if match(g, file) {
						idx, rule = i, g
					}
				}
			}
		}
		if byScope[idx] == nil {
			r := &Result{Scope: "Admin only", Owners: p.Admins, Paths: map[string]string{}, Reason: "pending"}
			if idx >= 0 {
				r.Scope = p.Scopes[idx].Name
				r.Owners = p.Scopes[idx].Owners
			}
			byScope[idx] = r
		}
		byScope[idx].Paths[file] = rule
	}
	var results []Result
	for i := -1; i < len(p.Scopes); i++ {
		r := byScope[i]
		if r == nil {
			continue
		}
		for _, actor := range append([]Actor{author}, approvers...) {
			if via := actor.owns(p.Admins); via != "" {
				r.By, r.Via, r.Reason = actor.Username, via, "admin_override"
				break
			}
			if via := actor.owns(r.Owners); via != "" {
				r.By, r.Via, r.Reason = actor.Username, via, "approved"
				if actor.ID == author.ID {
					r.Reason = "author"
				}
				break
			}
		}
		results = append(results, *r)
	}
	return results, nil
}
