package world_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	modulePath           = "RaiseMyFish"
	worldPkgPath         = modulePath + "/internal/world"
	mediaWatchPkgPrefix  = modulePath + "/internal/world/mediawatch"
	sandboxMockPkgPrefix = modulePath + "/internal/world/sandboxmock"
)

type goListPackage struct {
	ImportPath   string   `json:"ImportPath"`
	Imports      []string `json:"Imports"`
	Deps         []string `json:"Deps"`
	TestImports  []string `json:"TestImports"`
	XTestImports []string `json:"XTestImports"`
	GoFiles      []string `json:"GoFiles"`
	TestGoFiles  []string `json:"TestGoFiles"`
}

func TestWorldPackageImportsOnlyStdlib(t *testing.T) {
	modRoot := findModuleRoot(t)
	stdSet := loadStdlibSet(t, modRoot)

	pkgs := runGoListJSON(t, modRoot, worldPkgPath)
	if len(pkgs) != 1 {
		t.Fatalf("go list %s 返回 %d 个包，期望 1", worldPkgPath, len(pkgs))
	}
	pkg := pkgs[0]
	if len(pkg.GoFiles) == 0 {
		t.Fatalf("包 %s 未包含任何生产 .go 文件", worldPkgPath)
	}

	for _, imp := range pkg.Imports {
		if !isAllowedStdlib(imp, stdSet) {
			t.Errorf("%s 直接依赖了非标准库包: %s", worldPkgPath, imp)
		}
		if imp == "net/http" || strings.HasPrefix(imp, "net/http/") {
			t.Errorf("%s 禁止依赖 net/http: %s", worldPkgPath, imp)
		}
	}
	for _, dep := range pkg.Deps {
		if !isAllowedStdlib(dep, stdSet) {
			t.Errorf("%s 传递依赖了非标准库包: %s", worldPkgPath, dep)
		}
		if dep == "net/http" || strings.HasPrefix(dep, "net/http/") {
			t.Errorf("%s 禁止传递依赖 net/http: %s", worldPkgPath, dep)
		}
	}
}

func TestSandboxMockIsTestOnly(t *testing.T) {
	modRoot := findModuleRoot(t)
	pkgs := runGoListJSON(t, modRoot, "./internal/world/sandboxmock")
	if len(pkgs) != 1 {
		t.Fatalf("go list ./internal/world/sandboxmock 返回 %d 个包，期望 1", len(pkgs))
	}
	if len(pkgs[0].GoFiles) != 0 {
		t.Fatalf("sandboxmock 仅限 _test.go，检测到非测试文件: %v", pkgs[0].GoFiles)
	}
	if len(pkgs[0].TestGoFiles) == 0 {
		t.Fatalf("sandboxmock 缺少 _test.go 测试文件")
	}
}

func TestAutonomyZeroCouplingToConcreteWorlds(t *testing.T) {
	modRoot := findModuleRoot(t)
	pkgs := runGoListJSON(t, modRoot, "./internal/autonomy/...")
	if len(pkgs) == 0 {
		t.Fatalf("go list ./internal/autonomy/... 未返回任何包")
	}
	if violations := checkAutonomyCoupling(pkgs); len(violations) > 0 {
		t.Fatalf("检测到 internal/autonomy/... 对具体世界的非法耦合:\n%s", strings.Join(violations, "\n"))
	}
}

func TestCheckAutonomyCouplingDetectsViolations(t *testing.T) {
	clean := []goListPackage{
		{
			ImportPath: "RaiseMyFish/internal/autonomy/runtime",
			Imports:    []string{"context", "RaiseMyFish/internal/world"},
			Deps:       []string{"context", "encoding/json", "RaiseMyFish/internal/world"},
		},
	}
	if v := checkAutonomyCoupling(clean); len(v) != 0 {
		t.Fatalf("合规依赖不应报错: %v", v)
	}

	bad := []goListPackage{
		{
			ImportPath: "RaiseMyFish/internal/autonomy/decider",
			Imports:    []string{mediaWatchPkgPrefix},
			Deps:       []string{mediaWatchPkgPrefix, mediaWatchPkgPrefix + "/rss"},
		},
		{
			ImportPath:   "RaiseMyFish/internal/autonomy/runtime",
			Imports:      []string{"RaiseMyFish/internal/world"},
			Deps:         []string{"RaiseMyFish/internal/world", sandboxMockPkgPrefix},
			TestImports:  []string{mediaWatchPkgPrefix},
			XTestImports: []string{sandboxMockPkgPrefix},
		},
	}
	violations := checkAutonomyCoupling(bad)
	if len(violations) != 6 {
		t.Fatalf("期望捕获 6 条直接/传递耦合违规，实际 %d 条: %v", len(violations), violations)
	}
}

func checkAutonomyCoupling(pkgs []goListPackage) []string {
	var violations []string
	for _, pkg := range pkgs {
		for _, imp := range pkg.Imports {
			if isForbiddenWorldAdapter(imp) {
				violations = append(violations, pkg.ImportPath+" 直接导入了 "+imp)
			}
		}
		for _, dep := range pkg.Deps {
			if isForbiddenWorldAdapter(dep) {
				violations = append(violations, pkg.ImportPath+" 传递依赖了 "+dep)
			}
		}
		for _, imp := range pkg.TestImports {
			if isForbiddenWorldAdapter(imp) {
				violations = append(violations, pkg.ImportPath+" 内部测试直接导入了 "+imp)
			}
		}
		for _, imp := range pkg.XTestImports {
			if isForbiddenWorldAdapter(imp) {
				violations = append(violations, pkg.ImportPath+" 外部测试直接导入了 "+imp)
			}
		}
	}
	return violations
}

func isForbiddenWorldAdapter(importPath string) bool {
	return importPath == mediaWatchPkgPrefix ||
		strings.HasPrefix(importPath, mediaWatchPkgPrefix+"/") ||
		importPath == sandboxMockPkgPrefix ||
		strings.HasPrefix(importPath, sandboxMockPkgPrefix+"/")
}

func isAllowedStdlib(importPath string, stdSet map[string]struct{}) bool {
	if importPath == "unsafe" {
		return true
	}
	_, ok := stdSet[importPath]
	return ok
}

func findModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("获取当前目录失败: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("未能向上找到 go.mod")
		}
		dir = parent
	}
}

func loadStdlibSet(t *testing.T, modRoot string) map[string]struct{} {
	t.Helper()
	cmd := exec.Command("go", "list", "std")
	cmd.Dir = modRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("执行 go list std 失败: %v\n%s", err, string(out))
	}
	set := make(map[string]struct{})
	for _, line := range strings.Split(string(out), "\n") {
		pkg := strings.TrimSpace(line)
		if pkg != "" {
			set[pkg] = struct{}{}
		}
	}
	return set
}

func runGoListJSON(t *testing.T, modRoot string, patterns ...string) []goListPackage {
	t.Helper()
	args := append([]string{"list", "-json"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = modRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("执行 go %s 失败: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var pkgs []goListPackage
	for {
		var p goListPackage
		if err := dec.Decode(&p); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("解析 go list -json 输出失败: %v\n%s", err, string(out))
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}
