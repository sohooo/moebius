package gitrepo

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestOwnershipSnapshot(t *testing.T) {
	root := t.TempDir()
	repo := initRepoWithCommit(t, root, "owners.yaml", "trusted")
	base := commitFiles(t, repo, root, "before", map[string]string{"a/file": "\x00binary", "mode": "plain"})
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	}
	git("branch", "protected", base.String())
	git("remote", "add", "origin", root)
	git("mv", "a/file", "other")
	git("update-index", "--chmod=+x", "mode")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "move")
	head, _ := repo.Head()
	r, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := r.Ownership(t.Context(), "protected", base.String(), head.Hash().String())
	if err != nil || !slices.Equal(snap.Paths, []string{"a/file", "mode", "other"}) {
		t.Fatal(snap, err)
	}
	proposed := commitFiles(t, repo, root, "proposal", map[string]string{"owners.yaml": "self grant"})
	snap, err = r.Ownership(t.Context(), "protected", base.String(), proposed.String())
	if err != nil || string(snap.Policy) != "trusted" || string(snap.Proposed) != "self grant" {
		t.Fatal(snap, err)
	}
	if err = os.Remove(filepath.Join(root, "owners.yaml")); err != nil {
		t.Fatal(err)
	}
	deleted := commitWorktree(t, repo, "remove")
	if _, err = r.Ownership(t.Context(), "protected", base.String(), deleted.String()); err == nil {
		t.Fatal("accepted deleted policy")
	}
}

func TestOwnershipRejectsIndirectEntries(t *testing.T) {
	for _, entry := range []string{"link", "policy link", "gitlink", "executable policy"} {
		t.Run(entry, func(t *testing.T) {
			root := t.TempDir()
			repo := initRepoWithCommit(t, root, "owners.yaml", "trusted")
			base, err := repo.Head()
			if err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) {
				cmd := exec.Command("git", args...)
				cmd.Dir = root
				if data, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, data)
				}
			}
			git("branch", "protected", base.Hash().String())
			git("remote", "add", "origin", root)
			switch entry {
			case "gitlink":
				git("update-index", "--add", "--cacheinfo", "160000,"+base.Hash().String()+",submodule")
			case "executable policy":
				git("update-index", "--chmod=+x", "owners.yaml")
			default:
				name := "link"
				if entry == "policy link" {
					name = "owners.yaml"
					if err := os.Remove(filepath.Join(root, name)); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("other", filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
				git("add", name)
			}
			git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "unsupported mode")
			head, err := repo.Head()
			if err != nil {
				t.Fatal(err)
			}
			r, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = r.Ownership(t.Context(), "protected", base.Hash().String(), head.Hash().String()); err == nil {
				t.Fatal("accepted unsupported change")
			}
		})
	}
}
