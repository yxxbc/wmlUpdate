package lab

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func suiteEcosystem(ctx context.Context, r *runner) {
	r.caseRun(ctx, "ecosystem", "catalog-valid", func(c context.Context) (outcome, error) {
		if err := ValidateEcosystemCatalog(r.ws.ModuleRoot); err != nil {
			return outcome{}, err
		}
		return outcome{details: map[string]any{
			"catalog": "ecosystem/catalog.json",
			"valid":   true,
		}}, nil
	})
	r.caseRun(ctx, "ecosystem", "python-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommand(c, r.ws, []string{"python3", "python"},
			[]string{"-m", "unittest", "discover", "-s", "ecosystem/python", "-q"})
	})
	r.caseRun(ctx, "ecosystem", "node-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommand(c, r.ws, []string{"node"}, []string{"ecosystem/node/test.mjs"})
	})
	r.caseRun(ctx, "ecosystem", "rust-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommandEnv(c, r.ws, []string{"cargo"},
			[]string{"test", "--quiet", "--locked", "--manifest-path", "ecosystem/rust/Cargo.toml"},
			[]string{"CARGO_TARGET_DIR=" + filepath.Join(r.ws.Root, "cargo-target")})
	})
	r.caseRun(ctx, "ecosystem", "ruby-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommand(c, r.ws, []string{"ruby"},
			[]string{"ecosystem/ruby/test_wml_update.rb"})
	})
	r.caseRun(ctx, "ecosystem", "java-adapter-conformance", func(c context.Context) (outcome, error) {
		return runJavaAdapter(c, r.ws)
	})
	r.caseRun(ctx, "ecosystem", "deno-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommand(c, r.ws, []string{"deno"}, []string{
			"run", "--allow-run", "--allow-read", "--allow-write", "--allow-env", "--allow-net",
			"ecosystem/deno/test.mjs",
		})
	})
	r.caseRun(ctx, "ecosystem", "perl-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommand(c, r.ws, []string{"perl"}, []string{
			"ecosystem/perl/test_wml_update.pl",
		})
	})
	r.caseRun(ctx, "ecosystem", "swift-adapter-conformance", func(c context.Context) (outcome, error) {
		return runSwiftAdapter(c, r.ws)
	})
	r.caseRun(ctx, "ecosystem", "csharp-adapter-conformance", func(c context.Context) (outcome, error) {
		return runCSharpAdapter(c, r.ws)
	})
	r.caseRun(ctx, "ecosystem", "php-adapter-conformance", func(c context.Context) (outcome, error) {
		return runAdapterCommand(c, r.ws, []string{"php"}, []string{
			"ecosystem/php/test_wml_update.php",
		})
	})
}

func runAdapterCommand(ctx context.Context, ws *Workspace, candidates []string, args []string) (outcome, error) {
	return runAdapterCommandEnv(ctx, ws, candidates, args, nil)
}

func runAdapterCommandEnv(ctx context.Context, ws *Workspace, candidates []string, args, extraEnv []string) (outcome, error) {
	var bin string
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			bin = path
			break
		}
	}
	if bin == "" {
		return outcome{}, skipf("none of %s is installed", strings.Join(candidates, ", "))
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, bin, args...)
	cmd.Dir = ws.ModuleRoot
	env := append(cmd.Environ(), "WML_UPDATE_BIN="+ws.Binary)
	env = append(env, extraEnv...)
	cmd.Env = env
	started := time.Now()
	data, err := cmd.CombinedOutput()
	output := strings.TrimSpace(string(data))
	if len(output) > 4000 {
		output = output[len(output)-4000:]
	}
	if err != nil {
		return outcome{}, fmt.Errorf("%s %s failed: %w\n%s", bin, strings.Join(args, " "), err, output)
	}
	return outcome{details: map[string]any{
		"interpreter": bin,
		"command":     strings.Join(args, " "),
		"duration_ms": time.Since(started).Milliseconds(),
		"output":      output,
	}}, nil
}

func runCSharpAdapter(ctx context.Context, ws *Workspace) (outcome, error) {
	dotnet, err := exec.LookPath("dotnet")
	if err != nil {
		return outcome{}, skipf("dotnet is not installed")
	}
	dir := filepath.Join(ws.Root, "csharp-test")
	if err := FreshDir(dir); err != nil {
		return outcome{}, err
	}
	for _, name := range []string{"WmlUpdate.cs", "WmlUpdateTest.cs", "WmlUpdateTest.csproj"} {
		data, err := os.ReadFile(filepath.Join(ws.ModuleRoot, "ecosystem", "csharp", name))
		if err != nil {
			return outcome{}, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return outcome{}, err
		}
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	started := time.Now()
	cmd := exec.CommandContext(cmdCtx, dotnet,
		"run", "--project", filepath.Join(dir, "WmlUpdateTest.csproj"), "-c", "Release")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(),
		"WML_UPDATE_BIN="+ws.Binary,
		"DOTNET_CLI_TELEMETRY_OPTOUT=1",
		"DOTNET_NOLOGO=1",
		"DOTNET_CLI_HOME="+filepath.Join(ws.Root, "dotnet-home"),
	)
	data, err := cmd.CombinedOutput()
	output := strings.TrimSpace(string(data))
	if len(output) > 4000 {
		output = output[len(output)-4000:]
	}
	if err != nil {
		return outcome{}, fmt.Errorf("dotnet run failed: %w\n%s", err, output)
	}
	return outcome{details: map[string]any{
		"interpreter": dotnet,
		"command":     "dotnet run WmlUpdateTest.csproj -c Release",
		"duration_ms": time.Since(started).Milliseconds(),
		"output":      output,
	}}, nil
}

func runSwiftAdapter(ctx context.Context, ws *Workspace) (outcome, error) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		return outcome{}, skipf("swiftc is not installed")
	}
	binDir := filepath.Join(ws.Root, "swift-bin")
	if err := FreshDir(binDir); err != nil {
		return outcome{}, err
	}
	binary := filepath.Join(binDir, binaryName("wml-swift-test"))
	cmdCtx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	started := time.Now()
	compile := exec.CommandContext(cmdCtx, swiftc,
		"-swift-version", "5", "-O", "-o", binary,
		"ecosystem/swift/WmlUpdate.swift", "ecosystem/swift/WmlUpdateTest.swift")
	compile.Dir = ws.ModuleRoot
	if data, err := compile.CombinedOutput(); err != nil {
		return outcome{}, fmt.Errorf("swiftc failed: %w\n%s", err, strings.TrimSpace(string(data)))
	}
	run := exec.CommandContext(cmdCtx, binary)
	run.Dir = ws.ModuleRoot
	run.Env = append(run.Environ(), "WML_UPDATE_BIN="+ws.Binary)
	data, err := run.CombinedOutput()
	output := strings.TrimSpace(string(data))
	if len(output) > 4000 {
		output = output[len(output)-4000:]
	}
	if err != nil {
		return outcome{}, fmt.Errorf("swift WmlUpdateTest failed: %w\n%s", err, output)
	}
	return outcome{details: map[string]any{
		"interpreter": swiftc,
		"command":     "swiftc + wml-swift-test",
		"duration_ms": time.Since(started).Milliseconds(),
		"output":      output,
	}}, nil
}

func runJavaAdapter(ctx context.Context, ws *Workspace) (outcome, error) {
	javac, err := exec.LookPath("javac")
	if err != nil {
		return outcome{}, skipf("javac is not installed")
	}
	java, err := exec.LookPath("java")
	if err != nil {
		return outcome{}, skipf("java is not installed")
	}
	classes := filepath.Join(ws.Root, "java-classes")
	if err := FreshDir(classes); err != nil {
		return outcome{}, err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	started := time.Now()
	compile := exec.CommandContext(cmdCtx, javac, "-d", classes,
		"ecosystem/java/WmlUpdate.java", "ecosystem/java/WmlUpdateTest.java")
	compile.Dir = ws.ModuleRoot
	if data, err := compile.CombinedOutput(); err != nil {
		return outcome{}, fmt.Errorf("javac failed: %w\n%s", err, strings.TrimSpace(string(data)))
	}
	run := exec.CommandContext(cmdCtx, java, "-cp", classes, "WmlUpdateTest")
	run.Dir = ws.ModuleRoot
	run.Env = append(run.Environ(), "WML_UPDATE_BIN="+ws.Binary)
	data, err := run.CombinedOutput()
	output := strings.TrimSpace(string(data))
	if len(output) > 4000 {
		output = output[len(output)-4000:]
	}
	if err != nil {
		return outcome{}, fmt.Errorf("java WmlUpdateTest failed: %w\n%s", err, output)
	}
	return outcome{details: map[string]any{
		"interpreter": java,
		"command":     "javac + java WmlUpdateTest",
		"duration_ms": time.Since(started).Milliseconds(),
		"output":      output,
	}}, nil
}
