package report

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"helm.sh/helm/v3/pkg/downloader"

	"github.com/sohooo/moebius/internal/cli"
)

func TestBuildChartModeResolvesBaselineDependencies(t *testing.T) {
	t.Setenv("HELM_REPOSITORY_CONFIG", filepath.Join(t.TempDir(), "missing-repositories.yaml"))
	for _, chartPath := range []string{".", "app"} {
		for _, changeDependency := range []bool{false, true} {
			name := chartPath + "/unchanged-dependency"
			if changeDependency {
				name = chartPath + "/changed-dependency"
			}
			t.Run(name, func(t *testing.T) {
				root := t.TempDir()
				repo, err := git.PlainInit(root, false)
				if err != nil {
					t.Fatal(err)
				}
				chartRoot := filepath.Join(root, chartPath)
				dependencyPath := "sources/child"
				if chartPath != "." {
					dependencyPath = "../sources/child"
				}
				writeRootChart(t, chartRoot, "message: before\n", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: parent\ndata:\n  message: {{ .Values.message | quote }}\n")
				writeReportTestFile(t, filepath.Join(chartRoot, "Chart.yaml"), "apiVersion: v2\nname: app\nversion: 0.1.0\ndependencies:\n  - name: child\n    version: 1.0.0\n    repository: file://"+dependencyPath+"\n")
				writeReportTestFile(t, filepath.Join(root, "sources/child/Chart.yaml"), "apiVersion: v2\nname: child\nversion: 1.0.0\n")
				writeReportTestFile(t, filepath.Join(root, "sources/child/templates/configmap.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: child\ndata:\n  message: before\n")
				// Generate a genuine Helm lock, then keep the downloaded charts out of Git.
				manager := downloader.Manager{Out: io.Discard, ChartPath: chartRoot, RepositoryConfig: filepath.Join(root, "missing-repositories.yaml"), RepositoryCache: t.TempDir()}
				if err := manager.Build(); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(filepath.Join(chartRoot, "charts")); err != nil {
					t.Fatal(err)
				}
				writeReportTestFile(t, filepath.Join(chartRoot, ".gitignore"), "/charts/\n/artifacts/\n")
				main := commitReportRepo(t, repo, "main")
				setReportRepoMain(t, repo, main)
				writeReportTestFile(t, filepath.Join(chartRoot, "values.yaml"), "message: after\n")
				if changeDependency {
					writeReportTestFile(t, filepath.Join(root, "sources/child/templates/configmap.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: child\ndata:\n  message: after\n")
				}
				commitReportRepo(t, repo, "feature")
				if err := manager.Build(); err != nil {
					t.Fatal(err)
				}
				oldWD := chdirReportTest(t, root)
				defer restoreReportTestWD(t, oldWD)
				output := t.TempDir()
				reports, _, err := Build(cli.Options{BaseRef: "main", ChartPath: chartPath, OutputDir: output, ContextLines: 1})
				if err != nil {
					t.Fatal(err)
				}
				if len(reports) != 1 {
					t.Fatalf("expected one report: %#v", reports)
				}
				wantChanged := 1
				if changeDependency {
					wantChanged++
				}
				if reports[0].Added != 0 || reports[0].Removed != 0 || reports[0].Changed != wantChanged {
					t.Fatalf("dependency must be compared against its own baseline: %#v", reports[0])
				}
				baseline := readReportTestFile(t, filepath.Join(output, "baseline/chart/app/rendered.yaml"))
				if !strings.Contains(baseline, "name: child") || !strings.Contains(baseline, "message: before") {
					t.Fatalf("baseline missing original dependency: %s", baseline)
				}
			})
		}
	}
}
