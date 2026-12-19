package authorize

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sohooo/moebius/internal/gitlab"
)

const start = "<!-- mobius:ownership:start -->"
const end = "<!-- mobius:ownership:end -->"
const marker = "<!-- mobius:ownership -->"

func (d Decision) pending() int {
	n := 0
	for _, r := range d.Scopes {
		if r.Reason == "pending" {
			n++
		}
	}
	return n
}
func (d Decision) summary() string {
	var missing []string
	override := false
	for _, r := range d.Scopes {
		if r.Reason == "pending" {
			missing = append(missing, r.Scope)
		}
		if r.Reason == "admin_override" {
			override = true
		}
	}
	if d.Decision == "error" {
		return "⚠️ Ownership check failed · See the authorization job"
	}
	if len(missing) > 0 {
		more := ""
		if len(missing) > 3 {
			more = fmt.Sprintf(" and %d more", len(missing)-3)
			missing = missing[:3]
		}
		return fmt.Sprintf("⏳ Approval required · %d/%d scopes authorized · %s%s", len(d.Scopes)-d.pending(), len(d.Scopes), strings.Join(missing, ", "), more)
	}
	if override {
		return "🛡️ Authorized by administrator override"
	}
	return fmt.Sprintf("✅ Approved · %d/%d scopes authorized", len(d.Scopes), len(d.Scopes))
}

func (d Decision) description(old string) (string, error) {
	if strings.Contains(old, start) || strings.Contains(old, end) {
		prefix, rest, ok := strings.Cut(old, start)
		if !ok || strings.Count(old, start) != 1 || strings.Count(old, end) != 1 {
			return "", errors.New("malformed ownership block")
		}
		body, suffix, found := strings.Cut(rest, end)
		body = strings.ReplaceAll(body, "\r\n", "\n")
		if !found || !strings.HasPrefix(body, "\n**") || !strings.HasSuffix(body, "\n") || strings.Count(body, "\n") != 2 {
			return "", errors.New("invalid ownership block")
		}
		old = prefix + strings.TrimPrefix(strings.TrimPrefix(suffix, "\r\n\r\n"), "\n\n")
	}
	block := fmt.Sprintf("%s\n**%s** · [Job #%d](%s) · `%.8s`\n%s", start, d.summary(), d.Job, d.JobURL, d.SHA, end)
	return block + "\n\n" + old, nil
}
func (d Decision) note() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n### Cluster ownership\n\n**%s**\n\n", marker, d.summary())
	if len(d.Scopes) > 0 {
		b.WriteString("| Scope | Owners | Decision |\n|---|---|---|\n")
		for _, r := range d.Scopes {
			owners := strings.Join(r.Owners, ", ")
			decision := r.Reason
			if decision == "pending" {
				owners = "@" + strings.Join(r.Owners, ", @")
			} else {
				decision += fmt.Sprintf(" · %s via %s", r.By, r.Via)
			}
			fmt.Fprintf(&b, "| %s | %s | %s |\n", r.Scope, owners, decision)
		}
	}
	if d.pending() > 0 {
		b.WriteString("\nApprove this revision in GitLab. If your approval predates the revision, withdraw it and approve again.\n")
	}
	for _, change := range d.Changes {
		fmt.Fprintf(&b, "\n- %s", change)
	}
	b.WriteString("\n\n<details><summary>Matched paths</summary>\n\n")
	for _, r := range d.Scopes {
		for _, file := range slices.Sorted(maps.Keys(r.Paths)) {
			safe := func(v string) string {
				return strings.NewReplacer("`", "ʼ", "\n", " ", "\r", " ", "@", "＠").Replace(v)
			}
			fmt.Fprintf(&b, "- `%s` → `%s`\n", safe(file), safe(r.Paths[file]))
			if b.Len() > 40000 {
				b.WriteString("\nSee authorization.json for all paths.\n")
				break
			}
		}
	}
	fmt.Fprintf(&b, "\n</details>\n\nHead `%.8s` · Target `%.8s` · Job #%d", d.SHA, d.Target, d.Job)
	return b.String()
}

func (s *service) publish() error {
	ctx, d := s.ctx, s.decision
	if _, err := hex.DecodeString(d.SHA); err != nil {
		return err
	}
	c, err := gitlab.New(s.opts.GitLabBaseURL, os.Getenv("MOBIUS_PUBLISH_TOKEN"), gitlab.TokenKindPrivate)
	if err != nil {
		return err
	}
	me, err := gitlab.Get[gitlab.User](ctx, c, "/user")
	if err != nil {
		return err
	}
	if me.ID <= 0 {
		return errors.New("unknown publisher")
	}
	notes, err := gitlab.Pages[gitlab.Note](ctx, c, s.path+"/notes")
	if err != nil {
		return err
	}
	if _, err = s.current(); err != nil {
		return err
	}
	project, iid := s.opts.ProjectID, fmt.Sprint(d.MR)
	if err = publishNote(ctx, c, project, iid, me.ID, notes, d.note()); err != nil {
		return err
	}
	// Read the latest human edits and report after writing the sticky note.
	m, err := s.current()
	if err != nil {
		return err
	}
	desc, err := d.description(m.Description)
	if err != nil {
		return err
	}

	if desc != m.Description {
		if _, err = c.UpdateMergeRequestDescription(ctx, project, iid, desc); err != nil {
			return err
		}
	}
	return nil
}
func publishNote(ctx context.Context, c *gitlab.Client, project, iid string, author int, notes []gitlab.Note, body string) error {
	for _, n := range notes {
		if n.Author.ID == author && strings.HasPrefix(n.Body, marker) {
			if n.Body == body {
				return nil
			}
			_, err := c.UpdateMergeRequestNote(ctx, project, iid, n.ID, body)
			return err
		}
	}
	_, err := c.CreateMergeRequestNote(ctx, project, iid, body)
	return err
}
