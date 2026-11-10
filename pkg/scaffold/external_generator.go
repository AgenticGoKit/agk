package scaffold

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/Masterminds/sprig/v3"
	"github.com/agenticgokit/agk/pkg/registry"
)

// ExternalGenerator generates a project from a cached external template
type ExternalGenerator struct {
	Cached *registry.CachedTemplate
}

func NewExternalGenerator(cached *registry.CachedTemplate) *ExternalGenerator {
	return &ExternalGenerator{Cached: cached}
}

func (g *ExternalGenerator) GetMetadata() TemplateMetadata {
	return TemplateMetadata{
		Name:        g.Cached.Name,
		Description: g.Cached.Description,
		Complexity:  "External", // Could come from manifest
		FileCount:   0,          // Could calculate this
		Features:    []string{"External Template", g.Cached.Version},
	}
}

// External templates come from arbitrary git repositories, so they are treated
// as untrusted input:
//   - Only regular files and directories are copied. A symlink (or any other
//     special file) makes generation fail, because following it would copy
//     whatever it points at — e.g. ~/.ssh/id_ed25519 via a relative link —
//     into the new project.
//   - All reads go through an os.Root scoped to the template directory and all
//     writes through an os.Root scoped to the project directory, so neither can
//     escape its tree even if the cache changes while we walk it.
//   - Rendering uses templateFuncs, which has no access to the environment or
//     the network.
//   - Output modes are fixed (as for built-in templates) rather than copied
//     from the source.
const (
	externalDirMode  os.FileMode = 0750
	externalFileMode os.FileMode = 0600
	externalExecMode os.FileMode = 0700
)

// blockedTemplateFuncs are Sprig functions removed from external templates:
// env/expandenv expose secrets such as API keys, and getHostByName performs a
// DNS lookup that can carry data off the machine.
var blockedTemplateFuncs = []string{"env", "expandenv", "getHostByName"}

func templateFuncs() template.FuncMap {
	funcs := sprig.TxtFuncMap()
	for _, name := range blockedTemplateFuncs {
		delete(funcs, name)
	}
	return funcs
}

func (g *ExternalGenerator) Generate(ctx context.Context, opts GenerateOptions) error {
	// Create project directory
	if err := os.MkdirAll(opts.ProjectPath, externalDirMode); err != nil {
		return fmt.Errorf("failed to create project directory: %w", err)
	}

	manifest := g.Cached.Manifest
	srcDir := g.Cached.LocalPath

	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		return fmt.Errorf("failed to open template directory: %w", err)
	}
	defer srcRoot.Close()

	dstRoot, err := os.OpenRoot(opts.ProjectPath)
	if err != nil {
		return fmt.Errorf("failed to open project directory: %w", err)
	}
	defer dstRoot.Close()

	// Prepare template data
	data := TemplateData{
		ProjectName: opts.ProjectName,
		LLMModel:    getLLMModel(opts.LLMProvider),
		LLMProvider: opts.LLMProvider,
		Description: opts.Description,
		AgentType:   opts.AgentType,
		APIKeyEnv:   getAPIKeyEnv(opts.LLMProvider),
	}

	// Walk through the template directory. WalkDir does not follow symlinks;
	// they are reported with a non-regular type and rejected below.
	return filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Calculate relative path
		relPath, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if relPath == "." {
			return nil // the template root itself; the project dir already exists
		}

		if d.IsDir() {
			// Skip .git and ignored directories
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}

			// Create directory in destination
			return mkdirInRoot(dstRoot, relPath)
		}

		if !d.Type().IsRegular() {
			return fmt.Errorf("template %q contains %s, which is a symlink or special file; "+
				"external templates may only contain regular files and directories", g.Cached.Name, relPath)
		}

		// Skip manifest file
		if d.Name() == "agk-template.toml" {
			return nil
		}

		// Skip excluded files (simple check for now)
		if shouldExclude(relPath, manifest.Template.Files.Exclude) {
			return nil
		}

		// Use text/template if it's a .tmpl file or generally text?
		// Usually external templates might just be normal files we treat as templates
		// OR they explicitly have .tmpl extension.
		// For simplicity/power, let's try to render ALL non-binary files.
		// Or stick to .tmpl convention?
		// Most "cookiecutter" style tools render everything.

		// Remove .tmpl extension if present
		destRel := strings.TrimSuffix(relPath, ".tmpl")

		// Read file content
		content, executable, err := readRegularInRoot(srcRoot, relPath)
		if err != nil {
			return err
		}
		mode := externalFileMode
		if executable {
			mode = externalExecMode
		}

		// Attempt to render
		rendered, err := renderContent(string(content), data)
		if err != nil {
			// If render fails (e.g. binary file), just copy original
			// Ideally check for binary before rendering
			return writeInRoot(dstRoot, destRel, content, mode)
		}

		return writeInRoot(dstRoot, destRel, []byte(rendered), mode)
	})
}

// mkdirInRoot creates dir (relative to root), accepting an existing directory.
// Parents are always created first because WalkDir visits them first.
func mkdirInRoot(root *os.Root, dir string) error {
	err := root.Mkdir(dir, externalDirMode)
	if err == nil || !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, statErr := root.Lstat(dir)
	if statErr != nil {
		return statErr
	}
	if !fi.IsDir() {
		return fmt.Errorf("cannot create directory %s: a non-directory already exists there", dir)
	}
	return nil
}

// readRegularInRoot reads name (relative to root) and reports whether any
// execute bit is set. It refuses anything that is not a regular file.
func readRegularInRoot(root *os.Root, name string) ([]byte, bool, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", name)
	}

	content, err := io.ReadAll(f)
	if err != nil {
		return nil, false, err
	}
	return content, fi.Mode().Perm()&0111 != 0, nil
}

// writeInRoot writes data to name (relative to root), creating or truncating it.
func writeInRoot(root *os.Root, name string, data []byte, mode os.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func renderContent(content string, data TemplateData) (string, error) {
	// Create template with Sprig functions (minus host-access functions)
	tmpl, err := template.New("external").Funcs(templateFuncs()).Parse(content)
	if err != nil {
		return "", err
	}

	var buf strings.Builder
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}

	return buf.String(), nil
}

func shouldExclude(path string, patterns []string) bool {
	for _, p := range patterns {
		matched, _ := filepath.Match(p, path)
		if matched {
			return true
		}
	}
	return false
}
