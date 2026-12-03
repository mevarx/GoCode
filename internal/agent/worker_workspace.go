package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mevarx/Perrin/internal/ignore"
	"github.com/mevarx/Perrin/internal/session"
	"github.com/mevarx/Perrin/internal/tools"
)

const (
	maxWorkerSnapshotBytes = 128 << 20
	maxWorkerPatchBytes    = 16 << 20
	maxWorkerPaths         = 30000
)

type workspaceFile struct {
	Data []byte
	Mode fs.FileMode
}

func (f *workspaceFile) state() tools.FileState {
	if f == nil {
		return tools.FileState{}
	}
	return tools.StateForBytes(f.Data, f.Mode)
}

type workerFileChange struct {
	Path   string
	Before *workspaceFile
	After  *workspaceFile
}

type workerPatch struct {
	ID    string
	Diff  string
	Files []workerFileChange
}

func (p *workerPatch) fileChanges() []tools.FileChange {
	changes := make([]tools.FileChange, 0, len(p.Files))
	for _, file := range p.Files {
		changes = append(changes, tools.FileChange{Path: file.Path, Before: file.Before.state(), After: file.After.state()})
	}
	return changes
}

type workerBaseline struct {
	files   map[string]*workspaceFile
	source  string
	matcher *ignore.SensitiveMatcher
}

// revision identifies the exact eligible paths, bytes and modes copied to
// this batch of isolated workers, including dirty files.
func (b *workerBaseline) revision() string {
	paths := make([]string, 0, len(b.files))
	for path := range b.files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	hash := sha256.New()
	for _, path := range paths {
		state := b.files[path].state()
		fmt.Fprintf(hash, "%s\x00%04o\x00%s\x00", filepath.ToSlash(path), state.Mode, state.Digest)
	}
	return fmt.Sprintf("sha256:%x", hash.Sum(nil))
}

func workspaceGit(ctx context.Context, root string, input []byte, args ...string) ([]byte, error) {
	return runWorkspaceGit(ctx, root, input, false, args...)
}

func runWorkspaceGit(ctx context.Context, root string, input []byte, userConfig bool, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(input)
	// Ignore inherited index/config overrides and prevent hooks in scratch
	// checkouts. In particular, a caller's GIT_INDEX_FILE must stay untouched.
	for _, env := range tools.ScrubbedEnv(nil) {
		if !strings.HasPrefix(strings.ToUpper(env), "GIT_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	if !userConfig {
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	}
	var out, stderr cappedBuffer
	out.limit, stderr.limit = maxWorkerPatchBytes, 2048
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if out.truncated {
		return nil, fmt.Errorf("git %s exceeded the output limit", args[0])
	}
	if err != nil {
		return []byte(out.String()), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return []byte(out.String()), nil
}

func captureWorkerBaseline(ctx context.Context, root string, patterns []string) (*workerBaseline, error) {
	if root == "" {
		return nil, errors.New("a Git workspace is required")
	}
	prefix, err := workspaceGit(ctx, root, nil, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(prefix)) != "" {
		return nil, errors.New("isolated workers require the root of a Git worktree")
	}
	matcher := ignore.NewSensitiveMatcher(ignore.LoadMatcher(root), patterns)
	files, err := workspaceFiles(ctx, root, root, matcher, nil)
	if err != nil {
		return nil, err
	}
	return &workerBaseline{files: files, source: root, matcher: matcher}, nil
}

func eligibleWorkerPath(path string) bool {
	if !filepath.IsLocal(path) || path == "." || strings.ContainsAny(filepath.ToSlash(path), "\\:") {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.EqualFold(part, ".git") || part == ".." || strings.TrimRight(part, ". ") != part {
			return false
		}
	}
	return true
}

// readWorkspaceFile refuses symlinks and special files. The rooted open also
// prevents a path raced during inspection from escaping the working tree.
func readWorkspaceFile(root *os.Root, path string, limit int64) (*workspaceFile, error) {
	if !eligibleWorkerPath(path) {
		return nil, fmt.Errorf("unsupported path %q", path)
	}
	for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", dir)
		}
	}
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s exceeds the workspace capture limit", path)
	}
	file, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s changed during capture", path)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || after.ModTime() != info.ModTime() || after.Size() != info.Size() {
		return nil, fmt.Errorf("%s changed or exceeded the limit during capture", path)
	}
	return &workspaceFile{Data: data, Mode: info.Mode().Perm()}, nil
}

func workspaceFiles(ctx context.Context, dir, source string, matcher *ignore.SensitiveMatcher, baseline map[string]*workspaceFile) (map[string]*workspaceFile, error) {
	paths, err := runWorkspaceGit(ctx, dir, nil, dir == source, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	listed := make(map[string]struct{}, len(baseline))
	for name := range strings.SplitSeq(string(paths), "\x00") {
		if name != "" {
			listed[filepath.FromSlash(name)] = struct{}{}
		}
	}
	for name := range baseline {
		listed[name] = struct{}{}
	}
	identities := tools.SensitiveIdentitySet(dir, matcher)
	files := make(map[string]*workspaceFile)
	var total int64
	for path := range listed {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fullPath := filepath.Join(source, path)
		if matcher.IsIgnored(fullPath, false) || matcher.IsSensitive(fullPath) != "" {
			continue
		}
		if info, err := root.Lstat(path); err == nil && tools.IsBlockedByIdentity(identities, info) {
			continue
		}
		file, err := readWorkspaceFile(root, path, maxWorkerSnapshotBytes-total)
		if err != nil {
			return nil, err
		}
		if file != nil {
			total += int64(len(file.Data))
			files[path] = file
		}
		if len(files) > maxWorkerPaths {
			return nil, errors.New("workspace has too many files to isolate")
		}
	}
	return files, nil
}

func (b *workerBaseline) checkout(ctx context.Context) (dir string, tree string, err error) {
	dir, err = os.MkdirTemp("", "perrin-worker-")
	if err != nil {
		return "", "", err
	}
	defer func(root string) {
		if err != nil {
			_ = os.RemoveAll(root)
		}
	}(dir)

	if _, err := workspaceGit(ctx, dir, nil, "init", "--quiet", "--template="); err != nil {
		return "", "", err
	}
	// Preserve worktree bytes even when the source has CRLF or clean filters.
	attributes := "* -text -crlf -filter -ident -working-tree-encoding\n"
	if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte(attributes), 0o600); err != nil {
		return "", "", err
	}
	for path, file := range b.files {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		target := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(target, file.Data, file.Mode); err != nil {
			return "", "", err
		}
		if err := os.Chmod(target, file.Mode); err != nil {
			return "", "", err
		}
	}
	if err := stageWorkerFiles(ctx, dir, b.files); err != nil {
		return "", "", err
	}
	out, err := workspaceGit(ctx, dir, nil, "write-tree")
	if err != nil {
		return "", "", err
	}
	tree = strings.TrimSpace(string(out))
	commit, err := workspaceGit(ctx, dir, nil, "-c", "user.name=Perrin", "-c", "user.email=worker@perrin.local",
		"commit-tree", tree, "-m", "Worker baseline")
	if err != nil {
		return "", "", err
	}
	if _, err := workspaceGit(ctx, dir, nil, "update-ref", "HEAD", strings.TrimSpace(string(commit))); err != nil {
		return "", "", err
	}
	return dir, tree, nil
}

func stageWorkerFiles(ctx context.Context, root string, files map[string]*workspaceFile) error {
	var paths strings.Builder
	for path := range files {
		paths.WriteString(filepath.ToSlash(path))
		paths.WriteByte(0)
	}
	if paths.Len() == 0 {
		return nil
	}
	_, err := workspaceGit(ctx, root, []byte(paths.String()), "--literal-pathspecs", "add", "-f", "--pathspec-from-file=-", "--pathspec-file-nul")
	return err
}

func (b *workerBaseline) collect(ctx context.Context, root, tree string) (*workerPatch, error) {
	after, err := workspaceFiles(ctx, root, b.source, b.matcher, b.files)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(b.files)+len(after))
	for path := range b.files {
		paths = append(paths, path)
	}
	for path := range after {
		if b.files[path] == nil {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	patch := &workerPatch{ID: session.GenerateID()}
	total := 0
	for _, path := range paths {
		old, newFile := b.files[path], after[path]
		if old.state() == newFile.state() {
			continue
		}
		if old != nil {
			total += len(old.Data)
		}
		if newFile != nil {
			total += len(newFile.Data)
		}
		if total > maxWorkerPatchBytes {
			return nil, errors.New("worker change exceeds the patch size limit")
		}
		patch.Files = append(patch.Files, workerFileChange{Path: path, Before: old, After: newFile})
	}
	if len(patch.Files) == 0 {
		return nil, nil
	}
	diff, err := workerTreeDiff(ctx, root, tree, after)
	if err != nil {
		return nil, err
	}
	patch.Diff = diff
	return patch, nil
}

func workerTreeDiff(ctx context.Context, root, tree string, after map[string]*workspaceFile) (string, error) {
	// Start the scratch index over from the full eligible result.
	if _, err := workspaceGit(ctx, root, nil, "read-tree", "--empty"); err != nil {
		return "", err
	}
	if err := stageWorkerFiles(ctx, root, after); err != nil {
		return "", err
	}
	diff, err := workspaceGit(ctx, root, nil, "diff", "--cached", "--binary", "--no-ext-diff", "--no-textconv", "--find-renames", tree, "--")
	return string(diff), err
}
