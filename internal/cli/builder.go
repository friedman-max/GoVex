package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/version"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/newoxanamerym/GoVex/internal/modfile"
	"github.com/newoxanamerym/GoVex/internal/parser"
	"github.com/newoxanamerym/GoVex/internal/vex"
	goxpkg "github.com/newoxanamerym/GoVex/pkg"
)

// BuildStats reports timings and counts from a Vex + Go build pass.
type BuildStats struct {
	GoxCompiled int
	GoxSkipped  int
	VexTime     time.Duration
	GoBuildTime time.Duration
	OutputPath  string
}

// Builder performs incremental Vex transpilation and Go compilation for a GoX project.
type Builder struct {
	ProjectDir       string
	WorkDir          string // Hidden `.gox/` workspace directory
	GenDir           string // Where Vex writes generated `*_gox.go` files
	HasCustomMain    bool   // True if the user provides their own root `main.go`
	ForceEmbeddedSDK bool   // Forces extracting the embedded runtime SDK into `.gox/_sdk/`
	hashes           map[string]string
}

// NewBuilder creates a Builder rooted at projectDir.
// If the project has no root `main.go`, all generated files live strictly inside `.gox/`
// (`.gox/gen/`, `.gox/main.go`, `.gox/go.mod`) so the project root stays completely clean.
func NewBuilder(projectDir string) (*Builder, error) {
	abs, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, err
	}
	workDir := filepath.Join(abs, ".gox")
	_, mainErr := os.Stat(filepath.Join(abs, "main.go"))
	hasCustomMain := mainErr == nil

	genDir := filepath.Join(workDir, "gen")
	if hasCustomMain {
		genDir = filepath.Join(abs, "gen")
	}

	return &Builder{
		ProjectDir:    abs,
		WorkDir:       workDir,
		GenDir:        genDir,
		HasCustomMain: hasCustomMain,
		hashes:        make(map[string]string),
	}, nil
}

// CompileGox scans ProjectDir for `.gox` files and compiles only those whose content changed.
func (b *Builder) CompileGox() (compiled int, skipped int, elapsed time.Duration, err error) {
	start := time.Now()
	var mf *modfile.ModFile
	if hasModFile(b.ProjectDir) {
		mf, err = modfile.Load(b.ProjectDir)
		if err != nil {
			return 0, 0, time.Since(start), err
		}
		for _, w := range mf.Warnings {
			fmt.Printf("  %s %s\n", Yellow("⚠"), Yellow(w.Format()))
		}
	}

	userMod := ""
	if userModBytes, readErr := os.ReadFile(filepath.Join(b.ProjectDir, "go.mod")); readErr == nil {
		userMod, _, _ = parseUserGoMod(string(userModBytes))
	}
	genMod := "__gox_internal__"
	if b.HasCustomMain && userMod != "" {
		genMod = userMod
	}

	err = filepath.WalkDir(b.ProjectDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == ".gox" || name == "node_modules" || name == "dist" || name == "gen" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".gox") || modfile.IsModFile(d.Name()) {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])

		if b.hashes[path] == hash {
			skipped++
			return nil
		}

		opts := vex.DefaultOptions()
		opts.ModFile = mf
		opts.GenModule = genMod
		opts.UserModule = userMod
		opts.ProjectDir = b.ProjectDir

		if _, err := vex.CompileFile(path, b.GenDir, opts); err != nil {
			return err
		}
		if astFile, parseErr := parser.Parse(string(data)); parseErr == nil {
			lintOpts := opts
			lintOpts.SourceFile = path
			for _, w := range vex.Lint(astFile, lintOpts) {
				fmt.Printf("  %s %s\n", Yellow("⚠"), Yellow(w.Format()))
			}
		}
		b.hashes[path] = hash
		compiled++
		return nil
	})
	elapsed = time.Since(start)
	return compiled, skipped, elapsed, err
}

// Build runs incremental Vex compilation followed by `go build`.
// When devMode is true, uses `-gcflags="-N -l"` for fastest incremental rebuilds.
// When devMode is false (production `gox build`), strips debug info (`-ldflags="-s -w" -trimpath`).
func (b *Builder) Build(outputBin string, devMode bool) (BuildStats, error) {
	var stats BuildStats
	compiled, skipped, vexDur, err := b.CompileGox()
	if err != nil {
		return stats, err
	}
	stats.GoxCompiled = compiled
	stats.GoxSkipped = skipped
	stats.VexTime = vexDur

	buildDir := b.ProjectDir
	if !b.HasCustomMain {
		if err := b.ensureAutoMain(); err != nil {
			return stats, err
		}
		buildDir = b.WorkDir
	}

	if !filepath.IsAbs(outputBin) {
		outputBin = filepath.Join(b.ProjectDir, outputBin)
	}
	if err := os.MkdirAll(filepath.Dir(outputBin), 0o755); err != nil {
		return stats, err
	}

	args := []string{"build"}
	if devMode {
		args = append(args, `-gcflags=-N -l`)
	} else {
		args = append(args, "-trimpath", `-ldflags=-s -w`)
	}
	args = append(args, "-o", outputBin, ".")

	goStart := time.Now()
	cmd := exec.Command("go", args...)
	cmd.Dir = buildDir
	out, err := cmd.CombinedOutput()
	stats.GoBuildTime = time.Since(goStart)
	stats.OutputPath = outputBin
	if err != nil {
		return stats, fmt.Errorf("go build failed:\n%s", strings.TrimSpace(string(out)))
	}
	return stats, nil
}

// findRootGox locates the project's entrypoint `App.gox` file:
//  1. `root` alias in `_mod.gox` or `_mods.gox` (must be named `App.gox`, or directory containing `App.gox`)
//  2. `core/App.gox`
//  3. `src/App.gox`
//  4. `App.gox`
func (b *Builder) findRootGox() (string, error) {
	if mf, err := modfile.Load(b.ProjectDir); err == nil {
		if rootPath, err := mf.Resolve("root"); err == nil {
			info, statErr := os.Stat(rootPath)
			if statErr != nil {
				return "", fmt.Errorf("root alias target not found (%s): %w", rootPath, statErr)
			}
			if info.IsDir() {
				candidate := filepath.Join(rootPath, "App.gox")
				if _, err := os.Stat(candidate); err != nil {
					return "", fmt.Errorf("root directory %s must contain App.gox", rootPath)
				}
				return candidate, nil
			}
			if filepath.Base(rootPath) != "App.gox" {
				return "", fmt.Errorf("root entrypoint must be named App.gox (got %s)", filepath.Base(rootPath))
			}
			return rootPath, nil
		}
	}

	candidates := []string{
		filepath.Join(b.ProjectDir, "core", "App.gox"),
		filepath.Join(b.ProjectDir, "src", "App.gox"),
		filepath.Join(b.ProjectDir, "App.gox"),
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("no entrypoint found: create core/App.gox (declaring `export component App()`) or set `root -> \"...\"` in _mod.gox")
}

const sdkMinGoVersion = "1.22"

// EnsureGoMod creates `.gox/` and writes `.gox/go.mod` (inheriting any optional root `go.mod` & `go.sum`).
func (b *Builder) EnsureGoMod() error {
	if err := os.MkdirAll(b.WorkDir, 0o755); err != nil {
		return err
	}

	goxRepoRoot := detectGoXRepoRoot()
	goVer := sdkMinGoVersion
	var userModName, extraDirectives string
	userModBytes, userModErr := os.ReadFile(filepath.Join(b.ProjectDir, "go.mod"))
	if userModErr == nil {
		var userGoVersion string
		userModName, extraDirectives, userGoVersion = parseUserGoMod(string(userModBytes))
		// The generated module cannot require less than its SDK dependency.
		if version.Compare("go"+userGoVersion, "go"+sdkMinGoVersion) > 0 {
			goVer = userGoVersion
		}
	}

	var goModBuf strings.Builder
	fmt.Fprintf(&goModBuf, "module __gox_internal__\n\ngo %s\n\n", goVer)
	fmt.Fprintf(&goModBuf, "require github.com/newoxanamerym/GoVex v0.0.0-00010101000000-000000000000\n")
	if !b.ForceEmbeddedSDK && localGoXRepoExists(goxRepoRoot) {
		fmt.Fprintf(&goModBuf, "replace github.com/newoxanamerym/GoVex => %s\n", goxRepoRoot)
	} else {
		if err := b.extractEmbeddedSDK(); err != nil {
			return fmt.Errorf("extract embedded SDK: %w", err)
		}
		fmt.Fprintf(&goModBuf, "replace github.com/newoxanamerym/GoVex => ./_sdk\n")
	}

	// If the user has an optional root `go.mod` (for local Go packages or third-party deps),
	// inherit its module path, requires, replaces, and go.sum automatically.
	if userModErr == nil {
		if userModName != "" && userModName != "github.com/newoxanamerym/GoVex" && userModName != "__gox_internal__" {
			fmt.Fprintf(&goModBuf, "\nrequire %s v0.0.0-00010101000000-000000000000\n", userModName)
			fmt.Fprintf(&goModBuf, "replace %s => %s\n", userModName, b.ProjectDir)
		}
		if extraDirectives != "" {
			goModBuf.WriteString("\n")
			goModBuf.WriteString(extraDirectives)
			goModBuf.WriteString("\n")
		}
		if sumBytes, err := os.ReadFile(filepath.Join(b.ProjectDir, "go.sum")); err == nil {
			_ = writeIfChanged(filepath.Join(b.WorkDir, "go.sum"), sumBytes)
		}
	}

	goModPath := filepath.Join(b.WorkDir, "go.mod")
	return writeIfChanged(goModPath, []byte(goModBuf.String()))
}

// ensureAutoMain generates `.gox/go.mod` and `.gox/main.go` mounting the root component.
func (b *Builder) ensureAutoMain() error {
	rootPath, err := b.findRootGox()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(rootPath)
	if err != nil {
		return err
	}
	astFile, err := parser.Parse(string(data))
	if err != nil {
		return fmt.Errorf("parse root %s: %w", rootPath, err)
	}

	var rootComp *parser.Component
	for _, c := range astFile.Components {
		if c.Name == "App" {
			rootComp = c
			break
		}
	}
	if rootComp == nil {
		return fmt.Errorf("root file %s must declare `export component App()`", rootPath)
	}
	if !rootComp.Exported {
		return fmt.Errorf("root component App() in %s must be exported: use `export component App()`", rootPath)
	}
	if len(rootComp.Params) > 0 {
		return fmt.Errorf("root component App() must take no parameters")
	}

	if err := b.EnsureGoMod(); err != nil {
		return err
	}

	appTitle := filepath.Base(b.ProjectDir)
	mainContent := fmt.Sprintf(`// Code generated by GoVex. DO NOT EDIT.
package main

import (
	"log"

	rootpkg "__gox_internal__/gen/%s"
	goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
	"github.com/newoxanamerym/GoVex/pkg/server"
)

func main() {
	app := server.New(%q, func(ctx *goxrt.Context) goxrt.Component {
		return rootpkg.New%s(ctx)
	})
	if err := app.ListenAndServe(":3000"); err != nil {
		log.Fatal(err)
	}
}
`, astFile.Module, appTitle, rootComp.Name)

	mainPath := filepath.Join(b.WorkDir, "main.go")
	return writeIfChanged(mainPath, []byte(mainContent))
}

func localGoXRepoExists(root string) bool {
	if !filepath.IsAbs(root) {
		return false
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(root, "pkg", "runtime", "runtime.go")); err != nil {
		return false
	}
	return true
}

// extractEmbeddedSDK materializes the bundled GoX runtime/server/styles SDK into `.gox/_sdk/`
// so a precompiled `gox` binary works standalone on any machine without the GoX source repo.
func (b *Builder) extractEmbeddedSDK() error {
	sdkRoot := filepath.Join(b.WorkDir, "_sdk")
	if err := os.MkdirAll(sdkRoot, 0o755); err != nil {
		return err
	}
	sdkGoMod := fmt.Sprintf("module github.com/newoxanamerym/GoVex\n\ngo %s\n", sdkMinGoVersion)
	if err := writeIfChanged(filepath.Join(sdkRoot, "go.mod"), []byte(sdkGoMod)); err != nil {
		return err
	}

	return fs.WalkDir(goxpkg.EmbeddedSDK, ".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == "." {
			return nil
		}
		dest := filepath.Join(sdkRoot, "pkg", filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		data, err := fs.ReadFile(goxpkg.EmbeddedSDK, path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return writeIfChanged(dest, data)
	})
}

func detectGoXRepoRoot() string {
	_, file, _, ok := runtime.Caller(0)
	if ok {
		// internal/cli/builder.go -> ../../
		return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	}
	cwd, _ := os.Getwd()
	return cwd
}

func hasModFile(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, modfile.FileName)); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(dir, modfile.AltFileName)); err == nil {
		return true
	}
	return false
}

func writeIfChanged(path string, content []byte) error {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == string(content) {
		return nil
	}
	return os.WriteFile(path, content, 0o644)
}

// parseUserGoMod extracts the module path, require/replace directives, and Go version from a root go.mod.
func parseUserGoMod(src string) (modName, directives, goVersion string) {
	var extra []string
	inBlock := false
	for _, rawLine := range strings.Split(src, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.HasPrefix(line, "module ") {
			modName = strings.TrimSpace(strings.TrimPrefix(line, "module "))
			continue
		}
		if fields := strings.Fields(line); !inBlock && len(fields) >= 2 && fields[0] == "go" {
			goVersion = fields[1]
			continue
		}
		if strings.HasPrefix(line, "toolchain ") {
			continue
		}
		if strings.HasPrefix(line, "require") || strings.HasPrefix(line, "replace") {
			extra = append(extra, rawLine)
			if strings.HasSuffix(line, "(") {
				inBlock = true
			}
			continue
		}
		if inBlock {
			extra = append(extra, rawLine)
			if line == ")" {
				inBlock = false
			}
		}
	}
	return modName, strings.Join(extra, "\n"), goVersion
}
