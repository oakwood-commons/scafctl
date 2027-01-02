// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package load

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// writeTree creates files (relative slash paths) and directories under dir.
func writeTree(t testing.TB, dir string, files map[string]string, dirs ...string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	for _, rel := range dirs {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, filepath.FromSlash(rel)), 0o750))
	}
}

const (
	// solutionTaskfile is taskfile content discovery treats as a solution.
	solutionTaskfile = "apiVersion: scafctl.io/v1\nkind: Solution\n"
	// goTaskfile is a go-task taskfile, which discovery skips.
	goTaskfile = "version: '3'\ntasks:\n  build:\n    cmds:\n      - echo hi\n"
)

// absDiscoveries rewrites relative slash paths in want to absolute paths under dir.
func absDiscoveries(dir string, want []Discovery) []Discovery {
	out := make([]Discovery, len(want))
	for i, d := range want {
		out[i] = Discovery{Path: filepath.Join(dir, filepath.FromSlash(d.Path)), IsActionFile: d.IsActionFile}
		if d.AlternatePath != "" {
			out[i].AlternatePath = filepath.Join(dir, filepath.FromSlash(d.AlternatePath))
		}
		if d.ProjectRoot != "" {
			out[i].ProjectRoot = filepath.Join(dir, filepath.FromSlash(d.ProjectRoot))
		}
		if len(d.SkippedPaths) > 0 {
			out[i].SkippedPaths = make([]string, len(d.SkippedPaths))
			for j, sp := range d.SkippedPaths {
				out[i].SkippedPaths[j] = filepath.Join(dir, filepath.FromSlash(sp))
			}
		}
	}
	return out
}

func TestDiscoverLoader_Discover(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		binaryName  string
		opts        []DiscoverOption
		files       map[string]string
		dirs        []string
		want        []Discovery
		wantErr     error
		wantErrText string
	}{
		{
			name:        "nothing found",
			wantErr:     ErrNoSolutionFound,
			wantErrText: filepath.Join("scafctl", "solution.yaml"),
		},
		{
			name:  "root solution file",
			files: map[string]string{"solution.yaml": ""},
			want:  []Discovery{{Path: "solution.yaml"}},
		},
		{
			name: "folder priority before file name priority",
			files: map[string]string{
				"solution.yaml":          "",
				".scafctl/scafctl.yaml":  "",
				"scafctl/taskfile.yml":   solutionTaskfile,
				"scafctl/solution.json":  "",
				"unrelated/solution.yml": "",
			},
			want: []Discovery{
				{Path: "scafctl/solution.json"},
				{Path: "scafctl/taskfile.yml"},
				{Path: ".scafctl/scafctl.yaml"},
				{Path: "solution.yaml"},
			},
		},
		{
			name:  "file name priority within a folder",
			files: map[string]string{"scafctl.yaml": "", "solution.yml": ""},
			want:  []Discovery{{Path: "solution.yml"}, {Path: "scafctl.yaml"}},
		},
		{
			name:    "solution mode ignores action files",
			files:   map[string]string{"actions.yaml": solutionTaskfile},
			wantErr: ErrNoSolutionFound,
		},
		{
			name:  "directories are skipped",
			files: map[string]string{"scafctl.yaml": ""},
			dirs:  []string{"solution.yaml"},
			want:  []Discovery{{Path: "scafctl.yaml"}},
		},
		{
			name:       "custom binary name",
			binaryName: "mycli",
			files:      map[string]string{"scafctl/solution.yaml": "", ".mycli/mycli.yml": ""},
			want:       []Discovery{{Path: ".mycli/mycli.yml"}},
		},
		{
			name:  "empty binary name uses default",
			files: map[string]string{settings.CliBinaryName + "/solution.yaml": ""},
			want:  []Discovery{{Path: settings.CliBinaryName + "/solution.yaml"}},
		},
		{
			name:       "duplicate candidates are reported once",
			binaryName: "solution",
			files:      map[string]string{"solution.yaml": ""},
			want:       []Discovery{{Path: "solution.yaml"}},
		},
		{
			name:  "action mode puts action files first with solution alternate",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction)},
			files: map[string]string{"scafctl/solution.yaml": "", "actions.yml": solutionTaskfile},
			want: []Discovery{
				{Path: "actions.yml", IsActionFile: true, AlternatePath: "scafctl/solution.yaml"},
				{Path: "scafctl/solution.yaml"},
			},
		},
		{
			name:  "action mode without solution file has no alternate",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction)},
			files: map[string]string{"actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: "actions.yaml", IsActionFile: true}},
		},
		{
			name:  "action mode falls back to solution file",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction)},
			files: map[string]string{"solution.yaml": ""},
			want:  []Discovery{{Path: "solution.yaml"}},
		},
		{
			name:    "action mode excludes taskfiles",
			opts:    []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction)},
			files:   map[string]string{"taskfile.yaml": solutionTaskfile},
			wantErr: ErrNoSolutionFound,
		},
		{
			name: "action mode with custom action files",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeAction),
				WithCustomActionFiles([]string{"deploy.yaml"}),
			},
			files: map[string]string{"deploy.yaml": solutionTaskfile, "actions.yaml": solutionTaskfile, "taskfile.yaml": solutionTaskfile},
			want: []Discovery{
				{Path: "deploy.yaml", IsActionFile: true, AlternatePath: "taskfile.yaml"},
				{Path: "taskfile.yaml"},
			},
		},
		{
			name:  "solution mode reports highest-priority actions file across folders",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeSolution)},
			files: map[string]string{"scafctl/solution.yaml": "", "scafctl/actions.yml": solutionTaskfile, "actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: "scafctl/solution.yaml", AlternatePath: "scafctl/actions.yml"}},
		},
		{
			name:  "solution mode finds actions file in another discovery folder",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeSolution)},
			files: map[string]string{"scafctl/solution.yaml": "", "actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: "scafctl/solution.yaml", AlternatePath: "actions.yaml"}},
		},
		{
			name:  "solution mode without actions file has no alternate",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeSolution)},
			files: map[string]string{"solution.yaml": ""},
			want:  []Discovery{{Path: "solution.yaml"}},
		},
		{
			name:  "resolver mode prefers solution over higher-folder actions and records alternate without ambiguity",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver)},
			files: map[string]string{"scafctl/actions.yaml": solutionTaskfile, "solution.yaml": ""},
			want:  []Discovery{{Path: "solution.yaml", AlternatePath: "scafctl/actions.yaml"}},
		},
		{
			name:  "resolver mode falls back to actions.yaml when no solution exists",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver)},
			files: map[string]string{"actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: "actions.yaml", IsActionFile: true}},
		},
		{
			name:  "resolver mode skips go-task taskfile and falls back to actions.yaml",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver)},
			files: map[string]string{"taskfile.yaml": goTaskfile, "actions.yaml": solutionTaskfile},
			want: []Discovery{{
				Path:         "actions.yaml",
				IsActionFile: true,
				SkippedPaths: []string{"taskfile.yaml"},
			}},
		},
		{
			name:  "resolver mode keeps solution taskfile over actions.yaml",
			opts:  []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver)},
			files: map[string]string{"taskfile.yaml": solutionTaskfile, "actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: "taskfile.yaml", AlternatePath: "actions.yaml"}},
		},
		{
			name:       "resolver mode custom binary and custom action files prefers solution",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeResolver),
				WithCustomActionFiles([]string{"deploy.yaml"}),
			},
			files: map[string]string{".mycli/mycli.yaml": "", "mycli/deploy.yaml": solutionTaskfile, "actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: ".mycli/mycli.yaml", AlternatePath: "mycli/deploy.yaml"}},
		},
		{
			name:       "resolver mode custom binary and custom action files fallback",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeResolver),
				WithCustomActionFiles([]string{"deploy.yaml"}),
			},
			files: map[string]string{"mycli/deploy.yaml": solutionTaskfile, "actions.yaml": solutionTaskfile},
			want:  []Discovery{{Path: "mycli/deploy.yaml", IsActionFile: true}},
		},
		{
			name:        "resolver mode nothing found lists both solution and action candidates",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver)},
			wantErr:     ErrNoSolutionFound,
			wantErrText: "actions.yaml",
		},
		{
			name:  "zero-value solution mode skips empty actions.yaml as alternate",
			files: map[string]string{"solution.yaml": "", "actions.yaml": ""},
			want:  []Discovery{{Path: "solution.yaml"}},
		},
		{
			name:    "go-task taskfile is skipped",
			files:   map[string]string{"taskfile.yaml": goTaskfile},
			wantErr: ErrNoSolutionFound,
		},
		{
			name:  "go-task taskfile is skipped in favor of a later match",
			files: map[string]string{"scafctl/taskfile.yml": goTaskfile, "solution.yaml": ""},
			want: []Discovery{{
				Path:         "solution.yaml",
				SkippedPaths: []string{"scafctl/taskfile.yml"},
			}},
		},
		{
			name:  "taskfile with only a kind is kept",
			files: map[string]string{"taskfile.yml": "kind: Solution\n"},
			want:  []Discovery{{Path: "taskfile.yml"}},
		},
		{
			name:  "taskfile with only a spec is kept",
			files: map[string]string{"taskfile.yml": "spec:\n  resolvers: {}\n"},
			want:  []Discovery{{Path: "taskfile.yml"}},
		},
		{
			name:  "unparseable taskfile is kept so loading reports the error",
			files: map[string]string{"taskfile.yaml": "apiVersion: [\n"},
			want:  []Discovery{{Path: "taskfile.yaml"}},
		},
		{
			name:  "non-taskfile names are not inspected",
			files: map[string]string{"solution.yaml": goTaskfile},
			want:  []Discovery{{Path: "solution.yaml"}},
		},
		{
			name:       "additional solution files append after built-ins and deduplicate",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithAdditionalSolutionFiles([]string{"pipeline.yaml", "solution.yaml", "mycli.yaml", "workflow.yaml", "pipeline.yaml"}),
			},
			files: map[string]string{
				"solution.yaml": "apiVersion: scafctl.io/v1\n",
				"pipeline.yaml": "apiVersion: scafctl.io/v1\n",
				"workflow.yaml": "apiVersion: scafctl.io/v1\n",
			},
			want: []Discovery{
				{Path: "solution.yaml"},
				{Path: "pipeline.yaml"},
				{Path: "workflow.yaml"},
			},
		},
		{
			name:       "additional solution files honor folder priority with embedder binary name",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithAdditionalSolutionFiles([]string{"pipeline.yaml"}),
			},
			files: map[string]string{
				"mycli/pipeline.yaml": "apiVersion: scafctl.io/v1\n",
				"solution.yaml":       "apiVersion: scafctl.io/v1\n",
			},
			want: []Discovery{
				{Path: "mycli/pipeline.yaml"},
				{Path: "solution.yaml"},
			},
		},
		{
			name:       "resolver mode searches additional solution files before action fallback",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeResolver),
				WithCustomActionFiles([]string{"deploy.yaml"}),
				WithAdditionalSolutionFiles([]string{"pipeline.yaml"}),
			},
			files: map[string]string{
				"mycli/deploy.yaml": "apiVersion: scafctl.io/v1\n",
				"pipeline.yaml":     "apiVersion: scafctl.io/v1\n",
			},
			want: []Discovery{
				{Path: "pipeline.yaml", AlternatePath: "mycli/deploy.yaml"},
			},
		},
		{
			name: "action mode falls back to additional solution files when no action file exists",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeAction),
				WithAdditionalSolutionFiles([]string{"pipeline.yaml"}),
			},
			files: map[string]string{"pipeline.yaml": "apiVersion: scafctl.io/v1\n"},
			want:  []Discovery{{Path: "pipeline.yaml"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTree(t, dir, tt.files, tt.dirs...)
			ctx := provider.WithWorkingDirectory(t.Context(), dir)

			got, err := NewDiscoverLoader(nil, tt.binaryName, tt.opts...).Discover(ctx)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, got)
				assert.Contains(t, err.Error(), dir)
				if tt.wantErrText != "" {
					assert.Contains(t, err.Error(), tt.wantErrText)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, absDiscoveries(dir, tt.want), got)
		})
	}
}

func TestDiscoverLoader_Discover_StatFunc(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"solution.yaml": ""})
	ctx := provider.WithWorkingDirectory(t.Context(), dir)

	var calls []string
	stat := func(name string) (os.FileInfo, error) {
		calls = append(calls, name)
		return nil, os.ErrNotExist
	}

	dl := NewDiscoverLoader(nil, "scafctl", WithStatFunc(stat))
	_, err := dl.Discover(ctx)
	require.ErrorIs(t, err, ErrNoSolutionFound)
	assert.Len(t, calls, len(dl.folders)*len(dl.fileNames))
	assert.Equal(t, filepath.Join(dir, "scafctl", "solution.yaml"), calls[0])
}

func TestDiscoverLoader_Load(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		files     map[string]string
		fileOpts  []FileOption
		opts      []DiscoverOption
		wantPath  string
		wantName  string
		wantOther []string
		wantErr   error
		wantErrIn []string
	}{
		{
			name:     "single match",
			files:    map[string]string{"solution.yaml": validSolutionYAML},
			wantPath: "solution.yaml",
			wantName: "test-solution",
		},
		{
			name:      "low risk loads first match",
			files:     map[string]string{"scafctl/solution.yaml": validSolutionYAML, "solution.yaml": "not: [valid"},
			wantPath:  "scafctl/solution.yaml",
			wantName:  "test-solution",
			wantOther: []string{"solution.yaml"},
		},
		{
			name:      "high risk rejects multiple matches",
			files:     map[string]string{"scafctl/solution.yaml": validSolutionYAML, "solution.yaml": validSolutionYAML},
			opts:      []DiscoverOption{WithDiscoveryRisk(DiscoveryRiskHigh)},
			wantErr:   ErrAmbiguousSolution,
			wantErrIn: []string{filepath.Join("scafctl", "solution.yaml"), "-f/--file"},
		},
		{
			name:     "high risk allows single match",
			files:    map[string]string{"solution.yaml": validSolutionYAML},
			opts:     []DiscoverOption{WithDiscoveryRisk(DiscoveryRiskHigh)},
			wantPath: "solution.yaml",
			wantName: "test-solution",
		},
		{
			name:    "nothing found",
			wantErr: ErrNoSolutionFound,
		},
		{
			name:      "file loader error is returned",
			files:     map[string]string{"solution.json": undefinedDepJSON},
			wantErrIn: []string{"loading solution"},
		},
		{
			name:     "file loader options are honoured",
			files:    map[string]string{"solution.json": undefinedDepJSON},
			fileOpts: []FileOption{WithLenient()},
			wantPath: "solution.json",
			wantName: "lenient",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTree(t, dir, tt.files)
			ctx := provider.WithWorkingDirectory(t.Context(), dir)

			dl := NewDiscoverLoader(NewFileLoader(tt.fileOpts...), "scafctl", tt.opts...)
			got, err := dl.Load(ctx, source.Classification{Kind: source.KindAutoDiscover})
			if tt.wantErr != nil || len(tt.wantErrIn) > 0 {
				require.Error(t, err)
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
				}
				for _, s := range tt.wantErrIn {
					assert.Contains(t, err.Error(), s)
				}
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)

			wantPath := filepath.Join(dir, filepath.FromSlash(tt.wantPath))
			assert.Equal(t, tt.wantName, got.Solution.Metadata.Name)
			assert.Equal(t, wantPath, got.Solution.GetPath())
			assert.Equal(t, source.Classification{Kind: source.KindLocalFile, Ref: wantPath}, got.Source)
			require.NotNil(t, got.Discovery)
			assert.Equal(t, wantPath, got.Discovery.Path)

			var wantOther []string
			for _, p := range tt.wantOther {
				wantOther = append(wantOther, filepath.Join(dir, filepath.FromSlash(p)))
			}
			assert.Equal(t, wantOther, got.OtherMatches)
		})
	}
}

func TestDiscoverLoader_Load_UnsupportedKinds(t *testing.T) {
	t.Parallel()

	dl := NewDiscoverLoader(nil, "scafctl")
	for _, kind := range allKinds {
		if kind == source.KindAutoDiscover {
			continue
		}
		t.Run(kind.String(), func(t *testing.T) {
			t.Parallel()
			got, err := dl.Load(t.Context(), source.Classification{Kind: kind, Ref: "ref"})
			require.ErrorIs(t, err, ErrUnsupportedKind)
			assert.Contains(t, err.Error(), kind.String())
			assert.Nil(t, got)
		})
	}
}

func TestNewDiscoverLoader(t *testing.T) {
	t.Parallel()

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		dl := NewDiscoverLoader(nil, "")
		assert.NotNil(t, dl.files)
		assert.NotNil(t, dl.statFunc)
		assert.Equal(t, settings.DiscoveryModeSolution, dl.mode)
		assert.Equal(t, DiscoveryRiskLow, dl.risk)
		assert.Equal(t, settings.SolutionFoldersFor(settings.CliBinaryName), dl.folders)
		assert.Equal(t, settings.SolutionFileNamesFor(settings.CliBinaryName), dl.fileNames)
	})

	t.Run("options", func(t *testing.T) {
		t.Parallel()
		files := NewFileLoader()
		custom := []string{"deploy.yaml"}
		dl := NewDiscoverLoader(files, "mycli",
			WithDiscoveryMode(settings.DiscoveryModeAction),
			WithCustomActionFiles(custom),
			WithDiscoveryRisk(DiscoveryRiskHigh),
		)
		assert.Same(t, files, dl.files)
		assert.Equal(t, settings.DiscoveryModeAction, dl.mode)
		assert.Equal(t, DiscoveryRiskHigh, dl.risk)
		assert.Equal(t, custom, dl.customActionFiles)
		assert.Equal(t, settings.SolutionFoldersFor("mycli"), dl.folders)
		assert.Equal(t, settings.FileNamesForMode(settings.DiscoveryModeAction, "mycli", custom), dl.fileNames)
	})

	t.Run("resolver mode splits solution and fallback action files", func(t *testing.T) {
		t.Parallel()
		custom := []string{"deploy.yaml"}
		additional := []string{"pipeline.yaml", "mycli.yaml"}
		dl := NewDiscoverLoader(nil, "mycli",
			WithDiscoveryMode(settings.DiscoveryModeResolver),
			WithCustomActionFiles(custom),
			WithAdditionalSolutionFiles(additional),
		)
		assert.Equal(t, settings.DiscoveryModeResolver, dl.mode)
		assert.Equal(t, append(settings.SolutionFileNamesFor("mycli"), "pipeline.yaml"), dl.fileNames)
		assert.Equal(t, custom, dl.fallbackFileNames)
	})
}

func TestDiscoverLoader_ResolverMode_EmbedderZeroAmbiguityWarning(t *testing.T) {
	t.Parallel()

	t.Run("coexisting mycli solution and custom action file emit zero ambiguity warning", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"mycli.yaml":  validSolutionYAML,
			"deploy.yaml": validSolutionYAML,
		})
		ctx, errOut := verboseWriterCtx(provider.WithWorkingDirectory(t.Context(), dir))

		dl := NewDiscoverLoader(nil, "mycli",
			WithDiscoveryMode(settings.DiscoveryModeResolver),
			WithCustomActionFiles([]string{"deploy.yaml"}),
		)
		ms, err := dl.Load(ctx, source.Classification{Kind: source.KindAutoDiscover})
		require.NoError(t, err)
		assert.Empty(t, ms.OtherMatches, "action file must not appear as an alternate match when a solution file exists")

		ReportDiscovery(ctx, ms)
		assert.Contains(t, errOut.String(), "Using "+filepath.Join(dir, "mycli.yaml"))
		assert.NotContains(t, errOut.String(), "Multiple solution files found")
	})

	t.Run("custom action file loads when no solution file exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"deploy.yaml":  validSolutionYAML,
			"actions.yaml": "not: [valid",
		})
		ctx, errOut := verboseWriterCtx(provider.WithWorkingDirectory(t.Context(), dir))

		dl := NewDiscoverLoader(nil, "mycli",
			WithDiscoveryMode(settings.DiscoveryModeResolver),
			WithCustomActionFiles([]string{"deploy.yaml"}),
		)
		ms, err := dl.Load(ctx, source.Classification{Kind: source.KindAutoDiscover})
		require.NoError(t, err)
		require.NotNil(t, ms.Discovery)
		assert.True(t, ms.Discovery.IsActionFile)
		assert.Equal(t, filepath.Join(dir, "deploy.yaml"), ms.Discovery.Path)
		assert.Empty(t, ms.OtherMatches)

		ReportDiscovery(ctx, ms)
		assert.Contains(t, errOut.String(), "Using "+filepath.Join(dir, "deploy.yaml"))
		assert.NotContains(t, errOut.String(), "Multiple solution files found")
	})
}

// verboseWriterCtx returns ctx with a verbose, colorless writer whose stderr
// is captured in the returned buffer.
func verboseWriterCtx(ctx context.Context) (context.Context, *bytes.Buffer) {
	errOut := &bytes.Buffer{}
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errOut}, cliParams)
	return writer.WithWriter(ctx, w), errOut
}

func TestReportDiscovery(t *testing.T) {
	t.Parallel()

	t.Run("single match prints only the chosen path", func(t *testing.T) {
		t.Parallel()
		ctx, errOut := verboseWriterCtx(context.Background())
		ReportDiscovery(ctx, &MaterializedSolution{Discovery: &Discovery{Path: "/work/solution.yaml"}})
		assert.Contains(t, errOut.String(), "Using /work/solution.yaml")
		assert.NotContains(t, errOut.String(), "Multiple solution files found")
	})

	t.Run("single match with project root prints project root", func(t *testing.T) {
		t.Parallel()
		ctx, errOut := verboseWriterCtx(context.Background())
		ReportDiscovery(ctx, &MaterializedSolution{Discovery: &Discovery{Path: "/work/actions.yaml", ProjectRoot: "/work"}})
		assert.Contains(t, errOut.String(), "Using /work/actions.yaml (project root: /work)")
	})

	t.Run("multiple matches prints the others first", func(t *testing.T) {
		t.Parallel()
		ctx, errOut := verboseWriterCtx(context.Background())
		ReportDiscovery(ctx, &MaterializedSolution{
			Discovery:    &Discovery{Path: "/work/solution.yaml"},
			OtherMatches: []string{"/work/scafctl.yaml"},
		})
		assert.Contains(t, errOut.String(), "Multiple solution files found (also: /work/scafctl.yaml); using first match")
		assert.Contains(t, errOut.String(), "Using /work/solution.yaml")
	})

	t.Run("explicit source prints nothing", func(t *testing.T) {
		t.Parallel()
		ctx, errOut := verboseWriterCtx(context.Background())
		ReportDiscovery(ctx, &MaterializedSolution{})
		ReportDiscovery(ctx, nil)
		assert.Empty(t, errOut.String())
	})

	t.Run("no writer in context", func(t *testing.T) {
		t.Parallel()
		assert.NotPanics(t, func() {
			ReportDiscovery(context.Background(), &MaterializedSolution{
				Discovery:    &Discovery{Path: "/work/solution.yaml"},
				OtherMatches: []string{"/work/scafctl.yaml"},
			})
		})
	})
}

func TestDiscoverPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		binaryName string
		risk       DiscoveryRisk
		files      map[string]string
		want       string
		wantErr    error
		wantOut    []string
	}{
		{
			name:    "single match",
			files:   map[string]string{"solution.yaml": ""},
			want:    "solution.yaml",
			wantOut: []string{"Using "},
		},
		{
			name:    "low risk uses first match",
			files:   map[string]string{"scafctl/solution.yaml": "", "solution.yaml": ""},
			want:    "scafctl/solution.yaml",
			wantOut: []string{"Multiple solution files found (also: ", "using first match"},
		},
		{
			name:    "high risk rejects multiple matches",
			risk:    DiscoveryRiskHigh,
			files:   map[string]string{"scafctl/solution.yaml": "", "solution.yaml": ""},
			wantErr: ErrAmbiguousSolution,
		},
		{
			name:  "high risk allows single match",
			risk:  DiscoveryRiskHigh,
			files: map[string]string{"solution.yaml": ""},
			want:  "solution.yaml",
		},
		{
			name:    "nothing found",
			wantErr: ErrNoSolutionFound,
		},
		{
			name:       "binary name from context",
			binaryName: "mycli",
			files:      map[string]string{"scafctl/solution.yaml": "", "mycli/solution.yaml": ""},
			want:       "mycli/solution.yaml",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTree(t, dir, tt.files)
			ctx, errOut := verboseWriterCtx(provider.WithWorkingDirectory(t.Context(), dir))
			if tt.binaryName != "" {
				ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: tt.binaryName})
			}

			got, err := DiscoverPath(ctx, tt.risk)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Empty(t, got)
				assert.Empty(t, errOut.String())
				return
			}
			require.NoError(t, err)
			want := filepath.Join(dir, filepath.FromSlash(tt.want))
			assert.Equal(t, want, got)
			assert.Contains(t, errOut.String(), "Using "+want)
			for _, s := range tt.wantOut {
				assert.Contains(t, errOut.String(), s)
			}
		})
	}

	t.Run("resolver mode uses custom action files from context when no solution exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"mycli/deploy.yaml": solutionTaskfile})
		ctx := settings.IntoContext(provider.WithWorkingDirectory(t.Context(), dir), &settings.Run{
			BinaryName:               "mycli",
			ActionDiscoveryFileNames: []string{"deploy.yaml"},
		})

		got, err := DiscoverPath(ctx, DiscoveryRiskLow, WithDiscoveryMode(settings.DiscoveryModeResolver))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, "mycli", "deploy.yaml"), got)
	})

	t.Run("uses SolutionDiscoveryFileNames and falls back to config.Discovery.AdditionalFileNames", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"mycli/pipeline.yaml": "",
			"workflow.yaml":       "",
		})

		// Config fallback when settings.Run.SolutionDiscoveryFileNames is empty.
		cfgCtx := config.WithConfig(
			settings.IntoContext(provider.WithWorkingDirectory(t.Context(), dir), &settings.Run{BinaryName: "mycli"}),
			&config.Config{Discovery: config.DiscoveryConfig{AdditionalFileNames: []string{"workflow.yaml"}}},
		)
		gotCfg, err := DiscoverPath(cfgCtx, DiscoveryRiskLow)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, "workflow.yaml"), gotCfg)

		// Embedder settings.Run.SolutionDiscoveryFileNames takes precedence over config.
		overrideCtx := config.WithConfig(
			settings.IntoContext(provider.WithWorkingDirectory(t.Context(), dir), &settings.Run{
				BinaryName:                 "mycli",
				SolutionDiscoveryFileNames: []string{"pipeline.yaml"},
			}),
			&config.Config{Discovery: config.DiscoveryConfig{AdditionalFileNames: []string{"workflow.yaml"}}},
		)
		gotOverride, err := DiscoverPath(overrideCtx, DiscoveryRiskLow)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, "mycli", "pipeline.yaml"), gotOverride)

		// Config-derived slices on settings.Run refresh when config.FromContext updates.
		reloadedCtx := config.WithConfig(
			settings.IntoContext(provider.WithWorkingDirectory(t.Context(), dir), &settings.Run{
				BinaryName:                  "mycli",
				SolutionDiscoveryFileNames:  []string{"pipeline.yaml"},
				SolutionDiscoveryFromConfig: true,
			}),
			&config.Config{Discovery: config.DiscoveryConfig{AdditionalFileNames: []string{"workflow.yaml"}}},
		)
		gotReloaded, err := DiscoverPath(reloadedCtx, DiscoveryRiskLow)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, "workflow.yaml"), gotReloaded)
	})
}

func TestReportSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		c    source.Classification
		want string
	}{
		{name: "stdin", c: source.Classification{Kind: source.KindStdin, Ref: "-"}, want: "Loading solution from stdin"},
		{name: "local file", c: source.Classification{Kind: source.KindLocalFile, Ref: "./sol.yaml"}, want: "Loading solution from: ./sol.yaml"},
		{name: "catalog", c: source.Classification{Kind: source.KindBareName, Ref: "my-app@1.0.0"}, want: "Loading solution from: my-app@1.0.0"},
		{name: "auto-discover", c: source.Classification{Kind: source.KindAutoDiscover}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, errOut := verboseWriterCtx(context.Background())
			ReportSource(ctx, tc.c)
			if tc.want == "" {
				assert.Empty(t, errOut.String())
				return
			}
			assert.Contains(t, errOut.String(), tc.want)
		})
	}

	t.Run("no writer in context", func(t *testing.T) {
		t.Parallel()
		assert.NotPanics(t, func() {
			ReportSource(context.Background(), source.Classification{Kind: source.KindLocalFile, Ref: "x.yaml"})
		})
	})
}

func TestReportCatalogStatus(t *testing.T) {
	t.Parallel()

	servedWithRemote := &catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "my-app",
		Version: semver.MustParse("1.2.0"),
		Remote:  "ghcr.io/example/solutions",
	}
	servedNoRemote := &catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "my-app",
		Version: semver.MustParse("1.2.0"),
	}

	newWriterCtx := func(verbose, quiet bool) (context.Context, *bytes.Buffer, *bytes.Buffer) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		cliParams := settings.NewCliParams()
		cliParams.Verbose = verbose
		cliParams.IsQuiet = quiet
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: outBuf, ErrOut: errBuf}, cliParams)
		return writer.WithWriter(context.Background(), w), outBuf, errBuf
	}

	t.Run("pulled with remote writes to stderr and keeps stdout empty", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx(false, false)
		ReportCatalogStatus(ctx, &MaterializedSolution{Served: servedWithRemote, Pulled: true})
		assert.Empty(t, outBuf.String(), "stdout must stay completely empty")
		assert.Equal(t, "Pulled my-app@1.2.0 from ghcr.io/example/solutions\n", errBuf.String())
	})

	t.Run("pulled without remote omits from suffix", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx(false, false)
		ReportCatalogStatus(ctx, &MaterializedSolution{Served: servedNoRemote, Pulled: true})
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "Pulled my-app@1.2.0\n", errBuf.String())
	})

	t.Run("quiet suppresses pulled message", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx(false, true)
		ReportCatalogStatus(ctx, &MaterializedSolution{Served: servedWithRemote, Pulled: true})
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("cached local catalog is silent without verbose", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx(false, false)
		ReportCatalogStatus(ctx, &MaterializedSolution{Served: servedNoRemote, Pulled: false})
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("cached local catalog emits on stderr under verbose", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx(true, false)
		ReportCatalogStatus(ctx, &MaterializedSolution{Served: servedNoRemote, Pulled: false})
		assert.Empty(t, outBuf.String(), "stdout must stay completely empty")
		assert.Contains(t, errBuf.String(), "Using cached solution my-app@1.2.0 from local catalog")
	})

	t.Run("locally built artifact reports built rather than cached under verbose", func(t *testing.T) {
		t.Parallel()
		servedBuilt := &catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "my-app",
			Version: semver.MustParse("1.2.0"),
			Built:   true,
		}
		ctx, outBuf, errBuf := newWriterCtx(true, false)
		ReportCatalogStatus(ctx, &MaterializedSolution{Served: servedBuilt, Pulled: false})
		assert.Empty(t, outBuf.String(), "stdout must stay completely empty")
		assert.Contains(t, errBuf.String(), "Using built solution my-app@1.2.0 from local catalog")
		assert.NotContains(t, errBuf.String(), "Using cached solution")
	})

	t.Run("nil solution or non-catalog source is a no-op", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx(true, false)
		ReportCatalogStatus(ctx, nil)
		ReportCatalogStatus(ctx, &MaterializedSolution{})
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("no writer in context does not panic", func(t *testing.T) {
		t.Parallel()
		assert.NotPanics(t, func() {
			ReportCatalogStatus(context.Background(), &MaterializedSolution{Served: servedWithRemote, Pulled: true})
		})
	})
}

func BenchmarkDiscoverLoader_Load(b *testing.B) {
	dir := b.TempDir()
	writeTree(b, dir, map[string]string{"solution.yaml": validSolutionYAML})
	ctx := provider.WithWorkingDirectory(b.Context(), dir)
	dl := NewDiscoverLoader(nil, "scafctl")
	c := source.Classification{Kind: source.KindAutoDiscover}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := dl.Load(ctx, c); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDiscoverLoader_Load_AdditionalSolutionFiles(b *testing.B) {
	dir := b.TempDir()
	writeTree(b, dir, map[string]string{"pipeline.yaml": validSolutionYAML})
	ctx := provider.WithWorkingDirectory(b.Context(), dir)
	dl := NewDiscoverLoader(nil, "scafctl", WithAdditionalSolutionFiles([]string{"pipeline.yaml", "workflow.yaml"}))
	c := source.Classification{Kind: source.KindAutoDiscover}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := dl.Load(ctx, c); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDiscoverLoader_Load_ResolverFallback(b *testing.B) {
	dir := b.TempDir()
	writeTree(b, dir, map[string]string{"actions.yaml": validSolutionYAML})
	ctx := provider.WithWorkingDirectory(b.Context(), dir)
	dl := NewDiscoverLoader(nil, "scafctl", WithDiscoveryMode(settings.DiscoveryModeResolver))
	c := source.Classification{Kind: source.KindAutoDiscover}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := dl.Load(ctx, c); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkDiscoverLoader_Load_GoTaskTaskfile measures the cost of the
// taskfile content sniff when a go-task taskfile sits next to the solution.
func BenchmarkDiscoverLoader_Load_GoTaskTaskfile(b *testing.B) {
	dir := b.TempDir()
	writeTree(b, dir, map[string]string{
		"taskfile.yaml": goTaskfile,
		"solution.yaml": validSolutionYAML,
	})
	ctx := provider.WithWorkingDirectory(b.Context(), dir)
	dl := NewDiscoverLoader(nil, "scafctl")
	c := source.Classification{Kind: source.KindAutoDiscover}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := dl.Load(ctx, c); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkMayBeSolution measures the header sniff alone (the extra work the
// skip adds to discovery for each taskfile candidate).
func BenchmarkMayBeSolution(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "taskfile.yaml")
	require.NoError(b, os.WriteFile(path, []byte(goTaskfile), 0o600))
	dl := NewDiscoverLoader(nil, "scafctl")

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if dl.mayBeSolution(path) {
			b.Fatal("expected mayBeSolution false for go-task file")
		}
	}
}

func TestDiscoverLoader_Discover_VerboseSkipNote(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// A go-task taskfile loses to a later solution match; the skip is
	// reported through the writer when verbose output is enabled.
	writeTree(t, dir, map[string]string{"taskfile.yaml": goTaskfile, "solution.yaml": validSolutionYAML})
	ctx, errOut := verboseWriterCtx(provider.WithWorkingDirectory(t.Context(), dir))

	_, err := NewDiscoverLoader(nil, "scafctl").Discover(ctx)
	require.NoError(t, err)
	assert.Contains(t, errOut.String(), "Skipping "+filepath.Join(dir, "taskfile.yaml"))
	assert.Contains(t, errOut.String(), "not a scafctl file")
}

func TestDiscoverLoader_Discover_WalkParents(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		binaryName  string
		opts        []DiscoverOption
		files       map[string]string
		dirs        []string
		startSubdir string
		want        []Discovery
		wantErr     error
		wantErrText string
	}{
		{
			name:        "walks up nested folders to actions.yaml",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"actions.yaml": solutionTaskfile},
			dirs:        []string{"pkg/lint/sub"},
			startSubdir: "pkg/lint/sub",
			want:        []Discovery{{Path: "actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "walks up to actions.yml",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"actions.yml": solutionTaskfile},
			dirs:        []string{"cmd/app"},
			startSubdir: "cmd/app",
			want:        []Discovery{{Path: "actions.yml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "walks up to scafctl/actions.yaml and sets project root to parent",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"scafctl/actions.yaml": solutionTaskfile},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			want:        []Discovery{{Path: "scafctl/actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "walks up to .scafctl/actions.yaml and sets project root to parent",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{".scafctl/actions.yaml": solutionTaskfile},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			want:        []Discovery{{Path: ".scafctl/actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "starting inside .scafctl/templates/sub sets project root to enclosing root",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{".scafctl/actions.yaml": solutionTaskfile},
			dirs:        []string{".scafctl/templates/sub"},
			startSubdir: ".scafctl/templates/sub",
			want:        []Discovery{{Path: ".scafctl/actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "starting inside scafctl/templates/sub without .git sets project root to enclosing root",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"scafctl/actions.yaml": solutionTaskfile},
			dirs:        []string{"scafctl/templates/sub"},
			startSubdir: "scafctl/templates/sub",
			want:        []Discovery{{Path: "scafctl/actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "starting directly inside .scafctl sets project root to enclosing root",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{".scafctl/actions.yaml": solutionTaskfile},
			startSubdir: ".scafctl",
			want:        []Discovery{{Path: ".scafctl/actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "starting directly inside .scafctl with both actions.yaml and scafctl/solution.yaml sets project root to enclosing root",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{".scafctl/actions.yaml": solutionTaskfile, ".scafctl/scafctl/solution.yaml": ""},
			startSubdir: ".scafctl",
			want: []Discovery{
				{Path: ".scafctl/actions.yaml", IsActionFile: true, ProjectRoot: ".", AlternatePath: ".scafctl/scafctl/solution.yaml"},
				{Path: ".scafctl/scafctl/solution.yaml"},
			},
		},
		{
			name:       "starting inside embedder .mycli/templates/sub sets project root to enclosing root",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeAction),
				WithCustomActionFiles([]string{"deploy.yaml"}),
				WithWalkParents(true),
			},
			files:       map[string]string{".mycli/deploy.yaml": solutionTaskfile},
			dirs:        []string{".mycli/templates/sub"},
			startSubdir: ".mycli/templates/sub",
			want:        []Discovery{{Path: ".mycli/deploy.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "repository named scafctl with .git keeps scafctl as project root",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"scafctl/actions.yaml": solutionTaskfile},
			dirs:        []string{"scafctl/.git", "scafctl/pkg/sub"},
			startSubdir: "scafctl/pkg/sub",
			want:        []Discovery{{Path: "scafctl/actions.yaml", IsActionFile: true, ProjectRoot: "scafctl"}},
		},
		{
			name:       "custom binary and custom action files walk up and ignore default actions.yaml",
			binaryName: "mycli",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeAction),
				WithCustomActionFiles([]string{"deploy.yaml"}),
				WithWalkParents(true),
			},
			files: map[string]string{
				"actions.yaml":       solutionTaskfile,
				"mycli.yaml":         "",
				".mycli/deploy.yaml": solutionTaskfile,
			},
			dirs:        []string{"services/api"},
			startSubdir: "services/api",
			want:        []Discovery{{Path: ".mycli/deploy.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name: "ignores ancestor solution, scafctl, taskfile, and additional solution files",
			opts: []DiscoverOption{
				WithDiscoveryMode(settings.DiscoveryModeAction),
				WithAdditionalSolutionFiles([]string{"pipeline.yaml"}),
				WithWalkParents(true),
			},
			files: map[string]string{
				"solution.yaml": "",
				"scafctl.yaml":  "",
				"taskfile.yaml": solutionTaskfile,
				"pipeline.yaml": "",
			},
			dirs:        []string{"pkg/sub", ".git"},
			startSubdir: "pkg/sub",
			wantErr:     ErrNoSolutionFound,
			wantErrText: "or parent directories",
		},
		{
			name:        "cwd match wins over ancestor actions.yaml and leaves project root empty",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"actions.yaml": solutionTaskfile, "pkg/sub/solution.yaml": ""},
			startSubdir: "pkg/sub",
			want:        []Discovery{{Path: "pkg/sub/solution.yaml"}},
		},
		{
			name:        "nearest ancestor wins when multiple ancestors have actions.yaml",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"actions.yaml": solutionTaskfile, "apps/web/actions.yaml": solutionTaskfile},
			dirs:        []string{"apps/web/src/components"},
			startSubdir: "apps/web/src/components",
			want:        []Discovery{{Path: "apps/web/actions.yaml", IsActionFile: true, ProjectRoot: "apps/web"}},
		},
		{
			name:        "stops at .git directory boundary after checking that directory",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"outer/actions.yaml": solutionTaskfile},
			dirs:        []string{"outer/repo/.git", "outer/repo/pkg/sub"},
			startSubdir: "outer/repo/pkg/sub",
			wantErr:     ErrNoSolutionFound,
			wantErrText: "or parent directories",
		},
		{
			name:        "finds actions.yaml in the .git boundary directory itself",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"outer/actions.yaml": solutionTaskfile, "outer/repo/actions.yaml": solutionTaskfile},
			dirs:        []string{"outer/repo/.git", "outer/repo/pkg/sub"},
			startSubdir: "outer/repo/pkg/sub",
			want:        []Discovery{{Path: "outer/repo/actions.yaml", IsActionFile: true, ProjectRoot: "outer/repo"}},
		},
		{
			name:        "stops at .git regular file boundary for worktrees and submodules",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"outer/actions.yaml": solutionTaskfile, "outer/wt/.git": "gitdir: ../.git/worktrees/wt\n"},
			dirs:        []string{"outer/wt/pkg"},
			startSubdir: "outer/wt/pkg",
			wantErr:     ErrNoSolutionFound,
		},
		{
			name:        "does not escape when starting directory itself contains .git",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction), WithWalkParents(true)},
			files:       map[string]string{"outer/actions.yaml": solutionTaskfile},
			dirs:        []string{"outer/repo/.git"},
			startSubdir: "outer/repo",
			wantErr:     ErrNoSolutionFound,
		},
		{
			name:        "disabled when WithWalkParents is false",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeAction)},
			files:       map[string]string{"actions.yaml": solutionTaskfile},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			wantErr:     ErrNoSolutionFound,
		},
		{
			name:        "ignored in DiscoveryModeSolution",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeSolution), WithWalkParents(true)},
			files:       map[string]string{"actions.yaml": solutionTaskfile, "solution.yaml": ""},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			wantErr:     ErrNoSolutionFound,
		},
		{
			name:        "resolver mode disabled when WithWalkParents is false",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver)},
			files:       map[string]string{"actions.yaml": solutionTaskfile, "solution.yaml": ""},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			wantErr:     ErrNoSolutionFound,
		},
		{
			name:        "resolver mode walks up to parent solution.yaml and sets AlternatePath",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver), WithWalkParents(true)},
			files:       map[string]string{"actions.yaml": solutionTaskfile, "solution.yaml": ""},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			want:        []Discovery{{Path: "solution.yaml", ProjectRoot: ".", AlternatePath: "actions.yaml"}},
		},
		{
			name:        "resolver mode walks up to parent actions.yaml when no solution exists",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver), WithWalkParents(true)},
			files:       map[string]string{"actions.yaml": solutionTaskfile},
			dirs:        []string{"pkg/lint"},
			startSubdir: "pkg/lint",
			want:        []Discovery{{Path: "actions.yaml", IsActionFile: true, ProjectRoot: "."}},
		},
		{
			name:        "resolver mode stops at nearest ancestor with either file",
			opts:        []DiscoverOption{WithDiscoveryMode(settings.DiscoveryModeResolver), WithWalkParents(true)},
			files:       map[string]string{"solution.yaml": "", "apps/web/actions.yaml": solutionTaskfile},
			dirs:        []string{"apps/web/src"},
			startSubdir: "apps/web/src",
			want:        []Discovery{{Path: "apps/web/actions.yaml", IsActionFile: true, ProjectRoot: "apps/web"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			writeTree(t, root, tt.files, tt.dirs...)
			startDir := filepath.Join(root, filepath.FromSlash(tt.startSubdir))
			ctx := provider.WithWorkingDirectory(t.Context(), startDir)

			got, err := NewDiscoverLoader(nil, tt.binaryName, tt.opts...).Discover(ctx)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, got)
				assert.Contains(t, err.Error(), startDir)
				if tt.wantErrText != "" {
					assert.Contains(t, err.Error(), tt.wantErrText)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, absDiscoveries(root, tt.want), got)
		})
	}

	t.Run("stops at filesystem root when no .git boundary exists", func(t *testing.T) {
		t.Parallel()
		startDir := filepath.Join(string(filepath.Separator), "nonexistent-walk-root", "a", "b")
		ctx := provider.WithWorkingDirectory(t.Context(), startDir)

		var statCalls []string
		stat := func(name string) (os.FileInfo, error) {
			statCalls = append(statCalls, name)
			return nil, os.ErrNotExist
		}

		dl := NewDiscoverLoader(nil, "scafctl",
			WithDiscoveryMode(settings.DiscoveryModeAction),
			WithWalkParents(true),
			WithStatFunc(stat),
		)
		dl.evalSymlinks = func(p string) (string, error) { return p, nil }
		_, err := dl.Discover(ctx)
		require.ErrorIs(t, err, ErrNoSolutionFound)
		assert.Contains(t, statCalls, filepath.Join(string(filepath.Separator), ".git"))
		assert.Contains(t, statCalls, filepath.Join(string(filepath.Separator), "actions.yaml"))
	})

	t.Run("resolves symlinks before walking and refuses to cross real .git boundary", func(t *testing.T) {
		t.Parallel()
		root, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		writeTree(t, root, map[string]string{"outer/actions.yaml": solutionTaskfile}, "outer/repo/.git", "outer/repo/pkg/sub")

		shortcut := filepath.Join(root, "outer", "shortcut")
		target := filepath.Join(root, "outer", "repo", "pkg", "sub")
		if err := os.Symlink(target, shortcut); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}

		ctx := provider.WithWorkingDirectory(t.Context(), shortcut)
		_, err = NewDiscoverLoader(nil, "scafctl",
			WithDiscoveryMode(settings.DiscoveryModeAction),
			WithWalkParents(true),
		).Discover(ctx)
		require.ErrorIs(t, err, ErrNoSolutionFound)
		assert.False(t, HasSkippedFiles(err))

		// Adding actions.yaml inside the real repository root is discovered via the resolved path.
		writeTree(t, root, map[string]string{"outer/repo/actions.yaml": solutionTaskfile})
		got, err := NewDiscoverLoader(nil, "scafctl",
			WithDiscoveryMode(settings.DiscoveryModeAction),
			WithWalkParents(true),
		).Discover(ctx)
		require.NoError(t, err)
		assert.Equal(t, []Discovery{{
			Path:         filepath.Join(root, "outer", "repo", "actions.yaml"),
			IsActionFile: true,
			ProjectRoot:  filepath.Join(root, "outer", "repo"),
		}}, got)
	})

	t.Run("does not fall back to lexical walk when symlink resolution fails", func(t *testing.T) {
		t.Parallel()
		root, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		writeTree(t, root, map[string]string{"outer/actions.yaml": solutionTaskfile}, "outer")

		broken := filepath.Join(root, "outer", "broken")
		if err := os.Symlink(filepath.Join(root, "outer", "missing", "sub"), broken); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}

		ctx := provider.WithWorkingDirectory(t.Context(), broken)
		_, err = NewDiscoverLoader(nil, "scafctl",
			WithDiscoveryMode(settings.DiscoveryModeAction),
			WithWalkParents(true),
		).Discover(ctx)
		require.ErrorIs(t, err, ErrNoSolutionFound)
		assert.False(t, HasSkippedFiles(err))
	})

	t.Run("stops walk-up when context is cancelled", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeTree(t, root, map[string]string{"actions.yaml": solutionTaskfile, "solution.yaml": validSolutionYAML}, "a/b")
		ctx, cancel := context.WithCancel(provider.WithWorkingDirectory(t.Context(), filepath.Join(root, "a", "b")))
		cancel()

		for _, mode := range []settings.DiscoveryMode{settings.DiscoveryModeAction, settings.DiscoveryModeResolver} {
			_, err := NewDiscoverLoader(nil, "scafctl",
				WithDiscoveryMode(mode),
				WithWalkParents(true),
			).Discover(ctx)
			require.ErrorIs(t, err, ErrNoSolutionFound)
			assert.False(t, HasSkippedFiles(err))
		}
	})
}

func BenchmarkDiscoverLoader_Discover_WalkParents(b *testing.B) {
	root := b.TempDir()
	writeTree(b, root, map[string]string{"actions.yaml": solutionTaskfile}, ".git", "pkg/lint/sub")
	ctx := provider.WithWorkingDirectory(b.Context(), filepath.Join(root, "pkg", "lint", "sub"))
	dl := NewDiscoverLoader(nil, "scafctl",
		WithDiscoveryMode(settings.DiscoveryModeAction),
		WithWalkParents(true),
	)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := dl.Discover(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDiscoverLoader_UnrelatedActionFilesSkipped(t *testing.T) {
	t.Parallel()

	const foreignActions = "apiVersion: example.io/v1\nkind: Custom\nspec:\n  workflow:\n    actions: {}\n"

	t.Run("only unrelated actions.yaml returns ErrNoSolutionFound naming skipped file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"actions.yaml": foreignActions})
		ctx := provider.WithWorkingDirectory(t.Context(), dir)

		_, err := NewDiscoverLoader(nil, "scafctl", WithDiscoveryMode(settings.DiscoveryModeResolver)).Discover(ctx)
		require.ErrorIs(t, err, ErrNoSolutionFound)
		assert.True(t, HasSkippedFiles(err))
		assert.Contains(t, err.Error(), "skipped actions.yaml (not a scafctl file)")
	})

	t.Run("custom binary and custom action file names skipped file with custom binary", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"deploy.yaml": foreignActions})
		ctx := provider.WithWorkingDirectory(t.Context(), dir)

		_, err := NewDiscoverLoader(nil, "mycli",
			WithDiscoveryMode(settings.DiscoveryModeResolver),
			WithCustomActionFiles([]string{"deploy.yaml"}),
		).Discover(ctx)
		require.ErrorIs(t, err, ErrNoSolutionFound)
		assert.True(t, HasSkippedFiles(err))
		assert.Contains(t, err.Error(), "skipped deploy.yaml (not a mycli file)")
	})

	t.Run("unrelated actions.yaml beside solution.yaml is excluded from AlternatePath and recorded in SkippedPaths", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			"actions.yaml":  foreignActions,
			"solution.yaml": validSolutionYAML,
		})
		ctx := provider.WithWorkingDirectory(t.Context(), dir)

		resResolver, err := NewDiscoverLoader(nil, "scafctl", WithDiscoveryMode(settings.DiscoveryModeResolver)).Discover(ctx)
		require.NoError(t, err)
		require.Len(t, resResolver, 1)
		assert.Equal(t, filepath.Join(dir, "solution.yaml"), resResolver[0].Path)
		assert.Empty(t, resResolver[0].AlternatePath)

		resAction, err := NewDiscoverLoader(nil, "scafctl", WithDiscoveryMode(settings.DiscoveryModeAction)).Discover(ctx)
		require.NoError(t, err)
		require.Len(t, resAction, 1)
		assert.Equal(t, filepath.Join(dir, "solution.yaml"), resAction[0].Path)
		assert.False(t, resAction[0].IsActionFile)
		assert.Equal(t, []string{filepath.Join(dir, "actions.yaml")}, resAction[0].SkippedPaths)
	})

	t.Run("built-in solution.yaml with wrong header is never skipped", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"solution.yaml": foreignActions})
		ctx := provider.WithWorkingDirectory(t.Context(), dir)

		got, err := NewDiscoverLoader(nil, "scafctl", WithDiscoveryMode(settings.DiscoveryModeResolver)).Discover(ctx)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, filepath.Join(dir, "solution.yaml"), got[0].Path)
	})
}

func TestReportDiscoveryNotice_AndHelpers(t *testing.T) {
	t.Parallel()

	newWriterCtx := func(baseDir string, quiet bool) (context.Context, *bytes.Buffer, *bytes.Buffer) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = quiet
		cliParams.NoColor = true
		w := writer.New(&terminal.IOStreams{Out: outBuf, ErrOut: errBuf}, cliParams)
		ctx := writer.WithWriter(context.Background(), w)
		if baseDir != "" {
			ctx = provider.WithWorkingDirectory(ctx, baseDir)
		}
		return ctx, outBuf, errBuf
	}

	t.Run("solution in cwd without alternate prints nothing", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx("/repo", false)
		ReportDiscoveryNotice(ctx, &Discovery{Path: "/repo/solution.yaml"})
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("action fallback in cwd prints Using on stderr only", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx("/repo", false)
		ReportDiscoveryNotice(ctx, &Discovery{Path: "/repo/actions.yaml", IsActionFile: true})
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "Using actions.yaml\n", errBuf.String())
	})

	t.Run("solution with alternate in cwd prints one-line Also found hint on stderr", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx("/repo", false)
		ReportDiscoveryNotice(ctx, &Discovery{
			Path:          "/repo/solution.yaml",
			AlternatePath: "/repo/actions.yaml",
		})
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "Also found actions.yaml; use -f actions.yaml to target it.\n", errBuf.String())
	})

	t.Run("parent-walk match uses InvokingDirectory relative path and prints both lines when alternate exists", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx("/repo", false)
		ctx = provider.WithInvokingDirectory(ctx, "/repo/pkg/sub")
		ReportDiscoveryNotice(ctx, &Discovery{
			Path:          "/repo/solution.yaml",
			ProjectRoot:   "/repo",
			AlternatePath: "/repo/actions.yaml",
		})
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "Using ../../solution.yaml\nAlso found ../../actions.yaml; use -f ../../actions.yaml to target it.\n", errBuf.String())
	})

	t.Run("quiet suppresses all notices", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx("/repo", true)
		ReportDiscoveryNotice(ctx, &Discovery{
			Path:          "/repo/solution.yaml",
			ProjectRoot:   "/repo",
			AlternatePath: "/repo/actions.yaml",
		})
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("nil discovery or missing writer is a no-op", func(t *testing.T) {
		t.Parallel()
		ctx, outBuf, errBuf := newWriterCtx("/repo", false)
		ReportDiscoveryNotice(ctx, nil)
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
		ReportDiscoveryNotice(context.Background(), &Discovery{Path: "/repo/actions.yaml", IsActionFile: true})
	})

	t.Run("HasExplicitWorkingDirectory and FormatSkippedFiles", func(t *testing.T) {
		t.Parallel()
		assert.False(t, HasExplicitWorkingDirectory(context.Background()))
		assert.True(t, HasExplicitWorkingDirectory(provider.WithWorkingDirectory(context.Background(), "/repo")))
		assert.Empty(t, FormatSkippedFiles("/repo", nil, "scafctl"))
		assert.Equal(
			t,
			"skipped actions.yaml, taskfile.yaml (not a scafctl file)",
			FormatSkippedFiles("/repo", []string{"/repo/actions.yaml", "/repo/actions.yaml", "/repo/taskfile.yaml"}, ""),
		)
	})

	t.Run("Selection SkippedPaths and Local Discovery", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, (Selection{}).SkippedPaths())
		sel := Selection{Discovered: []Discovery{{Path: "/repo/solution.yaml", SkippedPaths: []string{"/repo/actions.yaml"}}}}
		assert.Equal(t, []string{"/repo/actions.yaml"}, sel.SkippedPaths())

		dir := t.TempDir()
		writeTree(t, dir, map[string]string{"actions.yaml": validSolutionYAML})
		rCtx := provider.WithWorkingDirectory(t.Context(), dir)
		r := NewRouter("scafctl", WithDiscoverOptions(WithDiscoveryMode(settings.DiscoveryModeResolver)))
		loc, err := Local(rCtx, r, "", DiscoveryRiskLow)
		require.NoError(t, err)
		defer func() { _ = loc.Close() }()
		require.NotNil(t, loc.Discovery)
		assert.True(t, loc.Discovery.IsActionFile)
	})

	t.Run("displayRelativePath handles shallow symlinks, non-depth-preserving symlinks, and unrelated trees", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "/other/actions.yaml", displayRelativePath("/repo/sub", "/other/actions.yaml"))
		assert.Equal(t, "../../actions.yaml", displayRelativePath("/repo/a/b", "/repo/actions.yaml"))
		assert.Equal(t, "/repo/actions.yaml", displayRelativePath("/repo/a/b/c/d/e", "/repo/actions.yaml"))

		rawRoot := t.TempDir()
		realRoot, err := filepath.EvalSymlinks(rawRoot)
		require.NoError(t, err)
		writeTree(t, realRoot, map[string]string{"repo/actions.yaml": validSolutionYAML}, "repo/a/b/c")

		aliasParent := filepath.Join(realRoot, "alias-repo")
		if err := os.Symlink(filepath.Join(realRoot, "repo"), aliasParent); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
		assert.Equal(t, "../actions.yaml", displayRelativePath(filepath.Join(aliasParent, "a"), filepath.Join(realRoot, "repo", "actions.yaml")))

		shortcut := filepath.Join(realRoot, "shortcut")
		require.NoError(t, os.Symlink(filepath.Join(realRoot, "repo", "a", "b", "c"), shortcut))
		target := filepath.Join(realRoot, "repo", "actions.yaml")
		assert.Equal(t, filepath.ToSlash(target), displayRelativePath(shortcut, target))
	})
}
