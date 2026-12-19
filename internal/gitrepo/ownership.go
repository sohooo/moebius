package gitrepo

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

type Snapshot struct {
	Policy, Proposed []byte
	Paths            []string
	Base             string
}

func policyBlob(tree *object.Tree) ([]byte, error) {
	f, err := tree.File("owners.yaml")
	if err != nil || f.Mode != filemode.Regular || f.Size > 1<<20 {
		return nil, fmt.Errorf("require regular owners.yaml (max 1 MiB)")
	}
	data, err := f.Contents()
	return []byte(data), err
}

// Ownership reads immutable trees. Never follow checkout symlinks or render files.
func (r *Repo) Ownership(ctx context.Context, branch, targetSHA, headSHA string) (Snapshot, error) {
	var s Snapshot
	if !plumbing.IsHash(targetSHA) || !plumbing.IsHash(headSHA) {
		return s, fmt.Errorf("invalid commit ID")
	}
	ref := plumbing.NewBranchReferenceName(branch)
	if err := ref.Validate(); err != nil {
		return s, err
	}
	cmd := exec.CommandContext(ctx, "git", "fetch", "--no-tags", "--no-recurse-submodules", "origin", ref.String())
	cmd.Dir = r.root
	if err := cmd.Run(); err != nil {
		return s, fmt.Errorf("fetch protected target: %w", err)
	}
	shallow, err := r.repo.Storer.Shallow()
	if err != nil || len(shallow) > 0 {
		return s, fmt.Errorf("require complete Git history (GIT_DEPTH=0)")
	}
	target, err := r.repo.CommitObject(plumbing.NewHash(targetSHA))
	if err != nil {
		return s, err
	}
	head, err := r.repo.CommitObject(plumbing.NewHash(headSHA))
	if err != nil {
		return s, err
	}
	bases, err := head.MergeBase(target)
	if err != nil || len(bases) != 1 {
		return s, fmt.Errorf("require unique merge base")
	}
	s.Base = bases[0].Hash.String()
	current, err := target.Tree()
	if err != nil {
		return s, err
	}
	s.Policy, err = policyBlob(current)
	if err != nil {
		return s, err
	}
	base, err := bases[0].Tree()
	if err != nil {
		return s, err
	}
	tree, err := head.Tree()
	if err != nil {
		return s, err
	}
	changes, err := object.DiffTreeWithOptions(ctx, base, tree, nil)
	if err != nil {
		return s, err
	}
	set := map[string]bool{}
	for _, ch := range changes {
		for _, side := range []object.ChangeEntry{ch.From, ch.To} {
			if side.Name == "" {
				continue
			}
			switch side.TreeEntry.Mode {
			case filemode.Regular, filemode.Executable:
			default:
				return s, fmt.Errorf("unsupported git mode for %q", side.Name)
			}
			if strings.ContainsRune(side.Name, 0) {
				return s, fmt.Errorf("invalid git name")
			}
			set[side.Name] = true
		}
	}
	if set["owners.yaml"] {
		s.Proposed, err = policyBlob(tree)
		if err != nil {
			return s, err
		}
	}
	for file := range set {
		s.Paths = append(s.Paths, file)
	}
	sort.Strings(s.Paths)
	return s, nil
}
