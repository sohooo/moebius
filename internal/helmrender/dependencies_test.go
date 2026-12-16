package helmrender

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/downloader"
	"helm.sh/helm/v3/pkg/getter"
)

func TestRenderDownloadsLockedDependencyWithoutConfiguredRepository(t *testing.T) {
	root := t.TempDir()
	packages := t.TempDir()
	writeChart(t, filepath.Join(root, "child"), map[string]string{"templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: locked-child\n"}, "")
	child, err := loader.Load(filepath.Join(root, "child"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chartutil.Save(child, packages); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(packages, "index.yaml"), "apiVersion: v1\nentries:\n  app:\n    - apiVersion: v2\n      name: app\n      version: 0.1.0\n      urls: [app-0.1.0.tgz]\n")
	server := httptest.NewServer(http.FileServer(http.Dir(packages)))
	defer server.Close()
	t.Setenv("HELM_REPOSITORY_CONFIG", filepath.Join(root, "repositories.yaml"))
	writeFile(t, filepath.Join(root, "repositories.yaml"), "apiVersion: v1\nrepositories: []\n")
	writeChart(t, filepath.Join(root, "parent"), nil, "")
	writeFile(t, filepath.Join(root, "parent/Chart.yaml"), "apiVersion: v2\nname: parent\nversion: 0.1.0\ndependencies:\n  - name: app\n    version: '>=0.1.0'\n    repository: "+server.URL+"\n")
	manager := downloader.Manager{Out: io.Discard, ChartPath: filepath.Join(root, "parent"), Getters: getter.All(cli.New()), RepositoryConfig: filepath.Join(root, "repositories.yaml"), RepositoryCache: t.TempDir()}
	if err := manager.Build(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "parent/charts")); err != nil {
		t.Fatal(err)
	}
	// A newer repository index must not move the locked baseline to a new version.
	writeFile(t, filepath.Join(packages, "index.yaml"), "apiVersion: v1\nentries:\n  app:\n    - apiVersion: v2\n      name: app\n      version: 9.0.0\n      urls: [unavailable-9.0.0.tgz]\n    - apiVersion: v2\n      name: app\n      version: 0.1.0\n      urls: [app-0.1.0.tgz]\n")
	rendered, err := New(t.TempDir()).Render(root, "parent", "", "", "test", "default", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, "name: locked-child") {
		t.Fatalf("missing locked dependency: %s", rendered)
	}
	if _, err := os.Stat(filepath.Join(root, "parent/charts")); !os.IsNotExist(err) {
		t.Fatalf("source modified: %v", err)
	}
}
