package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// treePaths 取出目录树中所有文件路径，便于断言。
func treePaths(t *testing.T, app *App) []string {
	t.Helper()
	rr := serve(t, app, http.MethodGet, "/api/tree", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	var body struct {
		Children []*TreeNode `json:"children"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("json: %v", err)
	}
	var out []string
	var walk func([]*TreeNode)
	walk = func(nodes []*TreeNode) {
		for _, n := range nodes {
			if n.Type == "file" {
				out = append(out, n.Path)
			}
			walk(n.Children)
		}
	}
	walk(body.Children)
	return out
}

func containsPath(paths []string, want string) bool {
	for _, p := range paths {
		if p == want {
			return true
		}
	}
	return false
}

// 目录树读取接口不应允许浏览器缓存，否则刷新页面仍拿到旧内容。
func TestTreeNoStore(t *testing.T) {
	app, _ := newTestApp(t)
	rr := serve(t, app, http.MethodGet, "/api/tree", nil)
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
}

func TestFileNoStore(t *testing.T) {
	app, root := newTestApp(t)
	writeTestFile(t, root, "a.md", "# A")
	mustReload(t, app)

	rr := serve(t, app, http.MethodGet, "/api/file?path=a.md", nil)
	if cc := rr.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
}

// 新增文章后不重启、不调用 /reload，只要重新请求 /api/tree 就应出现。
func TestTreeDetectsNewFileWithoutRestart(t *testing.T) {
	app, root := newTestApp(t)
	writeTestFile(t, root, "旧文章.md", "# 旧")
	mustReload(t, app)

	if got := treePaths(t, app); containsPath(got, "新文章.md") {
		t.Fatal("新文章不应已存在")
	}

	writeTestFile(t, root, "新文章.md", "# 新")
	// 绕过 watchInterval 节流，模拟真实场景里用户过了短暂时间再刷新
	time.Sleep(watchInterval + 50*time.Millisecond)

	got := treePaths(t, app)
	if !containsPath(got, "新文章.md") {
		t.Fatalf("新增文章未出现在目录树中: %v", got)
	}
}

// 删除文章后同样应自动消失，避免导航里出现 404 条目。
func TestTreeDetectsDeletedFileWithoutRestart(t *testing.T) {
	app, root := newTestApp(t)
	writeTestFile(t, root, "会被删除.md", "# x")
	writeTestFile(t, root, "保留.md", "# y")
	mustReload(t, app)

	if !containsPath(treePaths(t, app), "会被删除.md") {
		t.Fatal("前置条件失败：文件应存在")
	}

	if err := os.Remove(filepath.Join(root, "会被删除.md")); err != nil {
		t.Fatalf("删除文件: %v", err)
	}
	time.Sleep(watchInterval + 50*time.Millisecond)

	if containsPath(treePaths(t, app), "会被删除.md") {
		t.Fatal("已删除文章仍出现在目录树中")
	}
}

// 新增子目录同样要能被感知。
func TestTreeDetectsNewDirectoryWithoutRestart(t *testing.T) {
	app, root := newTestApp(t)
	writeTestFile(t, root, "a.md", "# a")
	mustReload(t, app)

	writeTestFile(t, root, "新目录/文章.md", "# 子目录文章")
	time.Sleep(watchInterval + 50*time.Millisecond)

	if !containsPath(treePaths(t, app), "新目录/文章.md") {
		t.Fatalf("新增子目录文章未出现: %v", treePaths(t, app))
	}
}

// 未发生变化时不应反复重建快照（指纹相同的短路逻辑）。
func TestSnapshotStableWhenNothingChanges(t *testing.T) {
	app, root := newTestApp(t)
	writeTestFile(t, root, "a.md", "# a")
	mustReload(t, app)

	first := app.currentSnapshot()
	time.Sleep(watchInterval + 50*time.Millisecond)
	second := app.refreshIfChanged()
	if first != second {
		t.Fatal("目录未变化时不应重建快照")
	}
}

// 文件内容变化（修改时间/大小改变）也应触发重建，保证 mtime 相关的展示正确。
func TestTreeDetectsModifiedFile(t *testing.T) {
	app, root := newTestApp(t)
	writeTestFile(t, root, "a.md", "# 短")
	mustReload(t, app)

	before := app.currentSnapshot()

	writeTestFile(t, root, "a.md", "# 这是一个明显更长的内容，用于改变文件大小")
	time.Sleep(watchInterval + 50*time.Millisecond)

	after := app.refreshIfChanged()
	if before == after {
		t.Fatal("文件修改后应重建快照")
	}
}

// 指纹应随文件增删改而改变，且与内容无关（只依赖元信息）。
func TestDiskFingerprintChanges(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "a.md", "# a")
	fp1 := diskFingerprint(root)
	if fp1 == "" || strings.HasPrefix(fp1, "walk-error") {
		t.Fatalf("指纹异常: %q", fp1)
	}

	if fp2 := diskFingerprint(root); fp2 != fp1 {
		t.Fatal("目录未变化时指纹应稳定")
	}

	writeTestFile(t, root, "b.md", "# b")
	if diskFingerprint(root) == fp1 {
		t.Fatal("新增文件后指纹应变化")
	}
}
