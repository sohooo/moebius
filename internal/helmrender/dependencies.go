package helmrender

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/downloader"
	"helm.sh/helm/v3/pkg/getter"
	"helm.sh/helm/v3/pkg/registry"
	"helm.sh/helm/v3/pkg/repo"
)

// loadLocalChart builds missing dependencies in a disposable tree. In particular,
// a Git baseline must resolve its own dependencies, not borrow the current ones.
func (r *Renderer) loadLocalChart(root, chartRef string) (*chart.Chart, error) {
	ch, err := loader.Load(filepath.Join(root, chartRef))
	if err != nil {
		return nil, err
	}
	if action.CheckDependencies(ch, ch.Metadata.Dependencies) == nil {
		return ch, nil
	}
	work, err := os.MkdirTemp("", "mobius-dependencies-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	if err := stageDependencyChart(root, chartRef, filepath.Join(work, "tree"), map[string]bool{}); err != nil {
		return nil, fmt.Errorf("prepare dependencies for %s: %w", chartRef, err)
	}
	settings := cli.New()
	settings.RepositoryCache = filepath.Join(r.cacheDir, "repository")
	if err := os.MkdirAll(settings.RepositoryCache, 0o755); err != nil {
		return nil, err
	}
	// Retain credentials and aliases for relevant repositories only. Otherwise
	// Helm also refreshes and loads indexes for unrelated user repositories.
	repositories := repo.NewFile()
	configured, err := repo.LoadFile(settings.RepositoryConfig)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if configured != nil {
		for _, entry := range configured.Repositories {
			for _, dep := range ch.Metadata.Dependencies {
				if dep.Repository == "@"+entry.Name || dep.Repository == "alias:"+entry.Name || strings.TrimSuffix(dep.Repository, "/") == strings.TrimSuffix(entry.URL, "/") {
					repositories.Update(entry)
					break
				}
			}
		}
	}
	for i, dep := range ch.Metadata.Dependencies {
		if !strings.HasPrefix(dep.Repository, "https://") && !strings.HasPrefix(dep.Repository, "http://") {
			continue
		}
		found := false
		for _, entry := range repositories.Repositories {
			if strings.TrimSuffix(entry.URL, "/") == strings.TrimSuffix(dep.Repository, "/") {
				found = true
				break
			}
		}
		if !found {
			repositories.Add(&repo.Entry{Name: fmt.Sprintf("mobius-dependency-%d", i), URL: dep.Repository})
		}
	}
	settings.RepositoryConfig = filepath.Join(work, "repositories.yaml")
	if err := repositories.WriteFile(settings.RepositoryConfig, 0o600); err != nil {
		return nil, err
	}
	client, err := registry.NewClient(registry.ClientOptCredentialsFile(settings.RegistryConfig))
	if err != nil {
		return nil, err
	}
	manager := downloader.Manager{
		Out: io.Discard, ChartPath: filepath.Join(work, "tree", chartRef),
		Getters: getter.All(settings), RegistryClient: client,
		RepositoryConfig: settings.RepositoryConfig, RepositoryCache: settings.RepositoryCache,
	}
	// Helm returns a plain error for a stale lock. Only this mismatch warrants
	// resolving from the chart again. Never retry download or auth failures.
	err = manager.Build()
	if err != nil && ch.Lock != nil && strings.HasPrefix(err.Error(), "the lock file (Chart.lock) is out of sync with the dependencies file (Chart.yaml)") {
		err = manager.Update()
		if err != nil {
			return nil, fmt.Errorf("resolve dependencies for %s from Chart.yaml after stale Chart.lock: %w", chartRef, err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("build dependencies for %s: %w", chartRef, err)
	}
	ch, err = loader.Load(manager.ChartPath)
	if err != nil {
		return nil, err
	}
	if err := action.CheckDependencies(ch, ch.Metadata.Dependencies); err != nil {
		return nil, fmt.Errorf("dependencies for %s: %w", chartRef, err)
	}
	return ch, nil
}

// Preserve repository-relative file:// paths without allowing them to escape the
// revision being compared. Each source is copied before Helm can write to it.
func stageDependencyChart(root, ref, dest string, seen map[string]bool) error {
	ref = filepath.Clean(ref)
	if !filepath.IsLocal(ref) {
		return fmt.Errorf("local dependency %q must be inside the repository", ref)
	}
	if seen[ref] {
		return nil
	}
	seen[ref] = true
	source := filepath.Join(root, ref)
	ch, err := loader.Load(source)
	if err != nil {
		return err
	}
	for _, file := range ch.Raw {
		if !filepath.IsLocal(file.Name) {
			return fmt.Errorf("invalid chart file %q", file.Name)
		}
		target := filepath.Join(dest, ref, file.Name)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, file.Data, 0o644); err != nil {
			return err
		}
	}
	for _, dep := range ch.Metadata.Dependencies {
		if strings.HasPrefix(dep.Repository, "file://") {
			local := strings.TrimPrefix(dep.Repository, "file://")
			if filepath.IsAbs(local) {
				return fmt.Errorf("local dependency %q must be repository-relative", local)
			}
			if err := stageDependencyChart(root, filepath.Join(ref, local), dest, seen); err != nil {
				return err
			}
		}
	}
	return nil
}
