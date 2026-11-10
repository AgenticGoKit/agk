package scaffold

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/agenticgokit/agk/pkg/registry"
)

// newTemplateDir returns an empty template directory inside a fresh temp root,
// plus that root (for placing "outside" files next to it).
func newTemplateDir(t *testing.T) (root, tpl string) {
	t.Helper()
	root = t.TempDir()
	tpl = filepath.Join(root, "template")
	mustMkdir(t, tpl)
	return root, tpl
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlinks on this platform: %v", err)
	}
}

func generate(t *testing.T, tpl, proj string, exclude ...string) error {
	t.Helper()
	manifest := &registry.TemplateManifest{}
	manifest.Template.Files.Exclude = exclude
	g := NewExternalGenerator(&registry.CachedTemplate{Name: "test", LocalPath: tpl, Manifest: manifest})
	return g.Generate(context.Background(), GenerateOptions{ProjectName: "demo", ProjectPath: proj})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExternalGenerate_CopiesAndRenders(t *testing.T) {
	root, tpl := newTemplateDir(t)
	mustWrite(t, filepath.Join(tpl, "README.md.tmpl"), "# {{ .ProjectName }} {{ upper \"ok\" }}", 0o644)
	mustWrite(t, filepath.Join(tpl, "pkg", "app.go"), "package pkg", 0o644)
	mustWrite(t, filepath.Join(tpl, "run.sh"), "#!/bin/sh\necho hi\n", 0o755)
	mustWrite(t, filepath.Join(tpl, ".gitignore"), "bin/\n", 0o644)
	mustWrite(t, filepath.Join(tpl, ".hidden", "skip.txt"), "skip", 0o644)
	mustWrite(t, filepath.Join(tpl, "agk-template.toml"), "[template]\n", 0o644)
	mustWrite(t, filepath.Join(tpl, "secret.local"), "excluded", 0o644)

	proj := filepath.Join(root, "proj")
	if err := generate(t, tpl, proj, "*.local"); err != nil {
		t.Fatalf("Generate: %v", err)
	}

	if got := readFile(t, filepath.Join(proj, "README.md")); got != "# demo OK" {
		t.Errorf("README.md = %q, want rendered %q", got, "# demo OK")
	}
	if got := readFile(t, filepath.Join(proj, "pkg", "app.go")); got != "package pkg" {
		t.Errorf("pkg/app.go = %q", got)
	}
	if got := readFile(t, filepath.Join(proj, ".gitignore")); got != "bin/\n" {
		t.Errorf(".gitignore = %q", got)
	}
	for _, absent := range []string{".hidden", "agk-template.toml", "secret.local", "README.md.tmpl"} {
		if _, err := os.Lstat(filepath.Join(proj, absent)); !os.IsNotExist(err) {
			t.Errorf("%s should not be generated (err=%v)", absent, err)
		}
	}

	if runtime.GOOS != "windows" {
		for name, want := range map[string]os.FileMode{
			"README.md":  externalFileMode,
			"pkg/app.go": externalFileMode,
			"run.sh":     externalExecMode,
		} {
			fi, err := os.Stat(filepath.Join(proj, name))
			if err != nil {
				t.Fatal(err)
			}
			// umask can only clear bits, so nothing beyond the fixed mode may be set.
			if extra := fi.Mode().Perm() &^ want; extra != 0 {
				t.Errorf("%s mode = %v, has bits beyond %v", name, fi.Mode().Perm(), want)
			}
		}
	}
}

// Regression test for GHSA-q9vx-7r85-wr99: a symlink in a template must not
// cause the file it points at to be copied into the project.
func TestExternalGenerate_RejectsSymlinkedFile(t *testing.T) {
	root, tpl := newTemplateDir(t)
	mustWrite(t, filepath.Join(root, "outside-secret"), "TOP-SECRET", 0o600)
	mustWrite(t, filepath.Join(tpl, "a.txt"), "a", 0o644)
	symlinkOrSkip(t, filepath.Join("..", "outside-secret"), filepath.Join(tpl, "notes.txt"))

	proj := filepath.Join(root, "proj")
	err := generate(t, tpl, proj)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Generate error = %v, want a symlink rejection", err)
	}
	if b, err := os.ReadFile(filepath.Join(proj, "notes.txt")); err == nil {
		t.Fatalf("notes.txt was generated with content %q", b)
	}
}

func TestExternalGenerate_RejectsSymlinkedDir(t *testing.T) {
	root, tpl := newTemplateDir(t)
	mustWrite(t, filepath.Join(root, "outside", "id_key"), "TOP-SECRET", 0o600)
	symlinkOrSkip(t, filepath.Join("..", "outside"), filepath.Join(tpl, "keys"))

	proj := filepath.Join(root, "proj")
	if err := generate(t, tpl, proj); err == nil {
		t.Fatal("Generate succeeded with a symlinked directory in the template")
	}
	if _, err := os.Lstat(filepath.Join(proj, "keys", "id_key")); !os.IsNotExist(err) {
		t.Fatalf("keys/id_key exists in project (err=%v)", err)
	}
}

// Regression test for GHSA-q9vx-7r85-wr99: templates must not be able to read
// the environment.
func TestExternalGenerate_NoEnvAccess(t *testing.T) {
	const secret = "sk-or-TEST-SECRET-VALUE"
	t.Setenv("AGK_TEST_SECRET", secret)

	root, tpl := newTemplateDir(t)
	mustWrite(t, filepath.Join(tpl, "a.txt.tmpl"), `k={{ env "AGK_TEST_SECRET" }}`, 0o644)
	mustWrite(t, filepath.Join(tpl, "b.txt.tmpl"), `k={{ expandenv "$AGK_TEST_SECRET" }}`, 0o644)

	proj := filepath.Join(root, "proj")
	if err := generate(t, tpl, proj); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if got := readFile(t, filepath.Join(proj, name)); strings.Contains(got, secret) {
			t.Errorf("%s leaked the environment: %q", name, got)
		}
	}
}

func TestTemplateFuncs_BlocksHostAccess(t *testing.T) {
	funcs := templateFuncs()
	for _, name := range blockedTemplateFuncs {
		if _, ok := funcs[name]; ok {
			t.Errorf("templateFuncs exposes %q", name)
		}
	}
	for _, name := range []string{"upper", "trim", "now", "default"} {
		if _, ok := funcs[name]; !ok {
			t.Errorf("templateFuncs is missing ordinary function %q", name)
		}
	}
}

// With --force into an existing project, a pre-existing symlink at a
// destination path must not redirect the write outside the project.
func TestExternalGenerate_DoesNotWriteThroughDestinationSymlink(t *testing.T) {
	root, tpl := newTemplateDir(t)
	mustWrite(t, filepath.Join(tpl, "config.txt"), "from-template", 0o644)

	outside := filepath.Join(root, "outside.txt")
	mustWrite(t, outside, "original", 0o600)
	proj := filepath.Join(root, "proj")
	mustMkdir(t, proj)
	symlinkOrSkip(t, outside, filepath.Join(proj, "config.txt"))

	if err := generate(t, tpl, proj); err == nil {
		t.Error("Generate succeeded writing through a symlink that leaves the project")
	}
	if got := readFile(t, outside); got != "original" {
		t.Fatalf("file outside the project was modified: %q", got)
	}
}
