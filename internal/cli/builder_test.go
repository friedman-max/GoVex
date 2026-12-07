package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuilderIncrementalAndProdBuild(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	if err := os.MkdirAll(coreDir, 0o755); err != nil {
		t.Fatal(err)
	}
	appSrc := `mod app

import "gox/styles"

export component App() {
    titleStyle := styles.Style{Color: styles.Colors.Blue600}
    return <h1 style={titleStyle}>Hello</h1>
}
`
	if err := os.WriteFile(filepath.Join(coreDir, "App.gox"), []byte(appSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}

	// First pass compiles core/App.gox
	compiled, skipped, _, err := b.CompileGox()
	if err != nil {
		t.Fatalf("CompileGox pass 1: %v", err)
	}
	if compiled != 1 || skipped != 0 {
		t.Fatalf("pass 1: compiled=%d skipped=%d, want 1/0", compiled, skipped)
	}

	// Second pass skips unchanged core/App.gox via SHA-256 hash cache
	compiled, skipped, _, err = b.CompileGox()
	if err != nil {
		t.Fatalf("CompileGox pass 2: %v", err)
	}
	if compiled != 0 || skipped != 1 {
		t.Fatalf("pass 2: compiled=%d skipped=%d, want 0/1", compiled, skipped)
	}

	// Full production single-binary build
	outBin := filepath.Join(t.TempDir(), "hello-prod")
	stats, err := b.Build(outBin, false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	info, err := os.Stat(stats.OutputPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty output binary at %s, err=%v", stats.OutputPath, err)
	}
}

func TestZeroBoilerplateCoreAppBuild(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	if err := os.MkdirAll(coreDir, 0o755); err != nil {
		t.Fatal(err)
	}

	appSrc := `mod app

import ("fmt")

export component App() {
    msg := fmt.Sprintf("hello %s", "gox")
    return (
        <div class="main">
            <h1>{msg}</h1>
        </div>
    )
}
`
	if err := os.WriteFile(filepath.Join(coreDir, "App.gox"), []byte(appSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	if b.HasCustomMain {
		t.Fatalf("expected HasCustomMain=false")
	}

	outBin := filepath.Join(dir, "dist", "app")
	stats, err := b.Build(outBin, false)
	if err != nil {
		t.Fatalf("zero-boilerplate Build failed: %v", err)
	}
	if _, err := os.Stat(stats.OutputPath); err != nil {
		t.Fatalf("missing output binary: %v", err)
	}
	// Ensure no `gen/` folder polluted the project root!
	if _, err := os.Stat(filepath.Join(dir, "gen")); !os.IsNotExist(err) {
		t.Fatalf("expected NO root gen/ folder; generated files must live inside .gox/")
	}
}

func TestProjectWithOptionalUserGoMod(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "core"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "services"), 0o755)

	// User's root go.mod
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module mytestapp\n\ngo 1.24\n"), 0o644)

	// User's pure Go backend package
	_ = os.WriteFile(filepath.Join(dir, "services", "greeter.go"), []byte(`package services

func Greeting() string { return "Hello from Go backend!" }
`), 0o644)

	// User's core/App.gox importing their own Go package
	_ = os.WriteFile(filepath.Join(dir, "core", "App.gox"), []byte(`mod app

import (
    "mytestapp/services"
)

export component App() {
    msg := services.Greeting()
    return (
        <div><h1>{msg}</h1></div>
    )
}
`), 0o644)

	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	outBin := filepath.Join(dir, "dist", "mytestapp")
	if _, err := b.Build(outBin, false); err != nil {
		t.Fatalf("Build with user go.mod failed: %v", err)
	}
	if _, err := os.Stat(outBin); err != nil {
		t.Fatalf("missing built binary: %v", err)
	}
}

func TestRenderErrorOverlayHTML(t *testing.T) {
	htmlOut := RenderErrorOverlayHTML("Go Build Error", "core/App.gox:7: undefined: <script>bad</script>")
	if !strings.Contains(htmlOut, "Go Build Error") {
		t.Fatalf("overlay missing stage title")
	}
	if strings.Contains(htmlOut, "<script>bad</script>") {
		t.Fatalf("overlay did not escape HTML in error message")
	}
	if !strings.Contains(htmlOut, "/_gox/dev-status") {
		t.Fatalf("overlay missing auto-reload polling script")
	}
}

func TestEmbeddedSDKStandaloneBuild(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	_ = os.MkdirAll(coreDir, 0o755)

	src := `mod App

import (
    "fmt"
    "gox/styles"
)

@style(
    .main { padding: 1rem; }
)

export component App() {
    msg := fmt.Sprintf("Hello %s", "Portable GoX")
    st := styles.Style{Bg: styles.Colors.Blue600, Color: styles.Colors.White}
    return (
        <div style={st} class="main"><h1>{msg}</h1></div>
    )
}
`
	if err := os.WriteFile(filepath.Join(coreDir, "App.gox"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatalf("NewBuilder: %v", err)
	}
	b.ForceEmbeddedSDK = true

	outBin := filepath.Join(dir, "dist", "portable-app")
	if _, err := b.Build(outBin, false); err != nil {
		t.Fatalf("standalone embedded SDK Build failed: %v", err)
	}

	goModBytes, err := os.ReadFile(filepath.Join(dir, ".gox", "go.mod"))
	if err != nil {
		t.Fatalf("read .gox/go.mod: %v", err)
	}
	goModStr := string(goModBytes)
	if !strings.Contains(goModStr, "replace github.com/newoxanamerym/GoVex => ./_sdk") {
		t.Fatalf("expected ./_sdk replace in .gox/go.mod, got:\n%s", goModStr)
	}
	if _, err := os.Stat(outBin); err != nil {
		t.Fatalf("missing standalone output binary: %v", err)
	}
}

func TestStrictRootAppEntrypoint(t *testing.T) {
	t.Run("rejects App.gox without App component", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "core"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "core", "App.gox"), []byte(`mod app
export component HelloApp() { return <h1>Hi</h1> }
`), 0o644)

		b, err := NewBuilder(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Build(filepath.Join(dir, "dist", "app"), false)
		if err == nil || !strings.Contains(err.Error(), "export component App()") {
			t.Fatalf("expected error requiring export component App(), got: %v", err)
		}
	})

	t.Run("rejects unexported App component", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "core"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "core", "App.gox"), []byte(`mod app
component App() { return <h1>Hi</h1> }
`), 0o644)

		b, err := NewBuilder(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Build(filepath.Join(dir, "dist", "app"), false)
		if err == nil || !strings.Contains(err.Error(), "must be exported") {
			t.Fatalf("expected error requiring exported App(), got: %v", err)
		}
	})

	t.Run("rejects _mod.gox root not named App.gox", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "core"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "_mod.gox"), []byte(`map { root -> "./core/Main.gox" }`), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "core", "Main.gox"), []byte(`mod app
export component App() { return <h1>Hi</h1> }
`), 0o644)

		b, err := NewBuilder(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Build(filepath.Join(dir, "dist", "app"), false)
		if err == nil || !strings.Contains(err.Error(), "App.gox") {
			t.Fatalf("expected error requiring App.gox filename, got: %v", err)
		}
	})

	t.Run("accepts App.gox with helper plus export component App", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.MkdirAll(filepath.Join(dir, "core"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "core", "App.gox"), []byte(`mod app
component Helper() { return <span>ok</span> }
export component App() { return <div><Helper /></div> }
`), 0o644)

		b, err := NewBuilder(dir)
		if err != nil {
			t.Fatal(err)
		}
		outBin := filepath.Join(dir, "dist", "app")
		if _, err := b.Build(outBin, false); err != nil {
			t.Fatalf("expected build to succeed, got: %v", err)
		}
	})
}

func TestEnsureGoModVersion(t *testing.T) {
	for _, tt := range []struct {
		name    string
		rootMod string
		want    string
	}{
		{name: "no root module", want: "1.22"},
		{name: "minimum version", rootMod: "module example.com/app\n\ngo 1.22\n", want: "1.22"},
		{name: "newer version", rootMod: "module example.com/app\n\ngo\t1.24.2 // project minimum\n", want: "1.24.2"},
		{name: "older version", rootMod: "module example.com/app\n\ngo 1.21\n", want: "1.22"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.rootMod != "" {
				if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(tt.rootMod), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			b, err := NewBuilder(dir)
			if err != nil {
				t.Fatal(err)
			}
			b.ForceEmbeddedSDK = true
			if err := b.EnsureGoMod(); err != nil {
				t.Fatal(err)
			}
			for _, mod := range []struct{ path, version string }{
				{"go.mod", tt.want},
				{filepath.Join("_sdk", "go.mod"), "1.22"},
			} {
				got, err := os.ReadFile(filepath.Join(b.WorkDir, mod.path))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(got), "\ngo "+mod.version+"\n") {
					t.Errorf("%s: expected go %s, got:\n%s", mod.path, mod.version, got)
				}
			}
		})
	}
}
