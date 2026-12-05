package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mevarx/Perrin/internal/provider"
	"github.com/mevarx/Perrin/internal/tools"
	"golang.org/x/mod/modfile"
)

const (
	goEditCheck      = "go_edit_diagnostics"
	goEditTimeout    = 10 * time.Second
	maxGoEditFiles   = 32
	maxGoEditReports = 16
)

func (a *AgentLoop) checksGoEdits() bool {
	return a.GoEditDiagnostics && !a.WorkerSettings.Runner.Restricted() &&
		strings.TrimSpace(a.VerifyCommand) == "" && (a.Approval == nil || !a.Approval.IsDenied(goEditCheck))
}

func (a *AgentLoop) runGoEditDiagnostics(ctx context.Context, edited map[string]struct{}) VerificationStatus {
	if ctx.Err() != nil {
		return VerifySkipped
	}
	ctx, cancel := context.WithTimeout(ctx, goEditTimeout)
	defer cancel()
	started := time.Now()
	check := a.goEditCheck
	if check == nil {
		check = a.collectGoEditDiagnostics
	}
	diagnostics, err := check(ctx, edited)
	evidence := VerificationEvidence{
		Command: "gopls check", Workspace: a.WorkspaceRoot, ExecutionPolicy: a.WorkerSettings.Runner.Mode(),
		DurationMS: time.Since(started).Milliseconds(), Status: VerifyPassed, Diagnostics: diagnostics,
	}
	notice := "[Go edit diagnostics] No errors reported for the edited Go files."
	switch {
	case ctx.Err() != nil:
		evidence.Status = VerifyTimedOut
		if errors.Is(ctx.Err(), context.Canceled) {
			evidence.Status = VerifySkipped
		}
		notice = "[Go edit diagnostics] Check interrupted."
	case err != nil:
		evidence.Status = VerifySkipped
		evidence.Output, _ = tools.RedactToolOutput(err.Error())
		notice = "[Go edit diagnostics] " + evidence.Output
	case len(diagnostics) > 0:
		evidence.Status = VerifyFailed
		var output strings.Builder
		for _, item := range diagnostics {
			fmt.Fprintf(&output, "%s:%d:%d: %s\n", item.Path, item.Line, item.Column, item.Message)
		}
		evidence.Output = strings.TrimSpace(output.String())
		notice = "[Go edit diagnostics] " + evidence.Output
		a.Session.AddMessage(provider.Message{Role: "user", Content: "[Perrin Go edit diagnostics] Repair these errors in the requested files and finish the requested edits.\n" + evidence.Output})
	}
	a.emit(LoopEvent{Kind: EventNotice, Text: notice, Verification: &evidence})
	return evidence.Status
}

func (a *AgentLoop) collectGoEditDiagnostics(ctx context.Context, edited map[string]struct{}) ([]VerificationDiagnostic, error) {
	if len(edited) > maxGoEditFiles {
		return nil, fmt.Errorf("check supports up to %d edited Go files per turn", maxGoEditFiles)
	}
	binary, err := exec.LookPath("gopls")
	if err != nil {
		return nil, errors.New("gopls is unavailable on PATH")
	}
	baseline, err := captureWorkerBaseline(ctx, a.WorkspaceRoot, a.WorkerSettings.SensitivePatterns)
	if err != nil {
		return nil, fmt.Errorf("capture workspace: %w", err)
	}
	paths := make([]string, 0, len(edited))
	for path := range edited {
		if filepath.IsAbs(path) {
			path, err = filepath.Rel(a.WorkspaceRoot, path)
			if err != nil {
				return nil, errors.New("edited Go path is outside the workspace")
			}
		}
		if baseline.files[path] == nil {
			return nil, errors.New("an edited Go file is absent from the eligible snapshot")
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	if err := validateGoDiagnosticModules(baseline.files, paths); err != nil {
		return nil, err
	}
	root, _, err := baseline.checkout(ctx)
	if err != nil {
		return nil, fmt.Errorf("create diagnostic workspace: %w", err)
	}
	defer os.RemoveAll(root)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve diagnostic workspace: %w", err)
	}
	workFile := "off"
	if baseline.files["go.work"] != nil {
		workFile = filepath.Join(resolvedRoot, "go.work")
	}
	args := []string{"check", "-severity=error"}
	for _, path := range paths {
		args = append(args, filepath.Join(resolvedRoot, path))
	}
	stdout, stderr := &cappedBuffer{limit: maxVerifyOutput}, &cappedBuffer{limit: 2048}
	env := append(goSemanticEnv(workFile), "CGO_ENABLED=0")
	if os.Getenv("GOCACHE") == "" {
		if _, err := os.UserCacheDir(); err != nil {
			env = append(env, "GOCACHE="+filepath.Join(resolvedRoot, ".perrin-go-build"))
		}
	}
	if _, err := os.UserConfigDir(); err != nil {
		env = append(env, "XDG_CONFIG_HOME="+filepath.Join(resolvedRoot, ".perrin-gopls-config"))
	}
	err = tools.RunWorkspaceProgram(ctx, resolvedRoot, binary, args, env, stdout, stderr)
	stderrText := strings.TrimSpace(stderr.String())
	if err != nil {
		if stderrText != "" {
			first, _, _ := strings.Cut(stderrText, "\n")
			return nil, fmt.Errorf("gopls check could not finish: %w: %s", err, first)
		}
		return nil, fmt.Errorf("gopls check could not finish: %w", err)
	}
	diagnostics, err := parseGoEditDiagnostics(stdout.String(), resolvedRoot, paths)
	if len(diagnostics) == 0 && stderrText != "" {
		first, _, _ := strings.Cut(stderrText, "\n")
		return nil, fmt.Errorf("gopls check did not return a complete result: %s", first)
	}
	if len(diagnostics) == 0 && stdout.truncated {
		return nil, errors.New("gopls check did not return a complete result")
	}
	return diagnostics, err
}

var goEditLocation = regexp.MustCompile(`^(.+?\.go):([0-9]+):([0-9]+)(?:-(?:[0-9]+:)?[0-9]+)?: (\S.*)$`)

func parseGoEditDiagnostics(stdout, root string, paths []string) ([]VerificationDiagnostic, error) {
	var reports []VerificationDiagnostic
	unrecognized := false
	for line := range strings.SplitSeq(strings.TrimSpace(stdout), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := goEditLocation.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if parts == nil {
			unrecognized = true
			continue
		}
		path := filepath.Clean(parts[1])
		if filepath.IsAbs(path) {
			var err error
			path, err = filepath.Rel(root, path)
			if err != nil {
				unrecognized = true
				continue
			}
		}
		if !slices.Contains(paths, path) {
			unrecognized = true
			continue
		}
		row, _ := strconv.Atoi(parts[2])
		column, _ := strconv.Atoi(parts[3])
		message, _ := tools.RedactToolOutput(parts[4])
		reports = append(reports, VerificationDiagnostic{Path: filepath.ToSlash(path), Line: row, Column: column, Message: message})
	}
	if len(reports) == 0 && unrecognized {
		return nil, errors.New("gopls check returned no usable diagnostics")
	}
	slices.SortFunc(reports, func(a, b VerificationDiagnostic) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Column, b.Column), cmp.Compare(a.Message, b.Message))
	})
	reports = slices.Compact(reports)
	return reports[:min(len(reports), maxGoEditReports)], nil
}

// Validate paths in the module manifests before starting Go tooling. The
// snapshot is self-contained for workspace modules and uses the Go cache for
// versioned dependencies.
func validateGoDiagnosticModules(files map[string]*workspaceFile, paths []string) error {
	modules := make(map[string]struct{})
	for _, name := range paths {
		dir := filepath.Dir(name)
		for {
			manifest := filepath.Join(dir, "go.mod")
			if files[manifest] != nil {
				modules[manifest] = struct{}{}
				break
			}
			if dir == "." {
				return errors.New("edited Go file has no eligible go.mod")
			}
			dir = filepath.Dir(dir)
		}
	}
	if work := files["go.work"]; work != nil {
		parsed, err := modfile.ParseWork("go.work", work.Data, nil)
		if err != nil {
			return errors.New("go.work could not be parsed")
		}
		for _, use := range parsed.Use {
			manifest, err := localGoDiagnosticModule(files, "go.work", use.Path)
			if err != nil {
				return err
			}
			modules[manifest] = struct{}{}
		}
		if err := validateGoDiagnosticReplacements(files, "go.work", parsed.Replace); err != nil {
			return err
		}
	}
	for name := range modules {
		parsed, err := modfile.Parse(name, files[name].Data, nil)
		if err != nil {
			return fmt.Errorf("%s could not be parsed", filepath.ToSlash(name))
		}
		if err := validateGoDiagnosticReplacements(files, name, parsed.Replace); err != nil {
			return err
		}
	}
	return nil
}

func validateGoDiagnosticReplacements(files map[string]*workspaceFile, manifest string, replacements []*modfile.Replace) error {
	for _, item := range replacements {
		if item.New.Version == "" {
			if _, err := localGoDiagnosticModule(files, manifest, item.New.Path); err != nil {
				return err
			}
		}
	}
	return nil
}

func localGoDiagnosticModule(files map[string]*workspaceFile, manifest, target string) (string, error) {
	path := filepath.Join(filepath.Dir(manifest), filepath.FromSlash(target), "go.mod")
	if filepath.IsAbs(target) || filepath.VolumeName(target) != "" || !eligibleWorkerPath(path) || files[path] == nil {
		return "", fmt.Errorf("%s references a local module outside the eligible snapshot", filepath.ToSlash(manifest))
	}
	return path, nil
}
