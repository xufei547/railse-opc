//go:build unix

package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestScratchDirsUnder(t *testing.T) {
	root := CleanCwd(t.TempDir())
	uid := os.Geteuid()
	base := filepath.Join(root, "claude-"+strconv.Itoa(uid))
	sess := filepath.Join(base, "-proj", "sess-1")
	if err := os.MkdirAll(filepath.Join(sess, "scratchpad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	got := scratchDirsUnder([]string{root}, uid, "sess-1")
	if !slices.Contains(got, sess) {
		t.Fatalf("应找到会话目录 %s，得到 %v", sess, got)
	}
	// 同一个根的另一种写法（符号链接）也认
	link := filepath.Join(CleanCwd(t.TempDir()), "tmplink")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	got = scratchDirsUnder([]string{root, link}, uid, "sess-1")
	if !slices.Contains(got, filepath.Join(link, "claude-"+strconv.Itoa(uid), "-proj", "sess-1")) {
		t.Errorf("链接写法也应列出，得到 %v", got)
	}
	for _, sid := range []string{"", "*", "sess-*", "../x", "a/b", "sess-2"} {
		if got := scratchDirsUnder([]string{root}, uid, sid); len(got) != 0 {
			t.Errorf("会话 id %q 不该给出目录，得到 %v", sid, got)
		}
	}
	if got := scratchDirsUnder([]string{root}, -1, "sess-1"); got != nil {
		t.Errorf("没有 uid 时不给目录，得到 %v", got)
	}
	// claude-<uid> 别人能进：不认
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := scratchDirsUnder([]string{root}, uid, "sess-1"); got != nil {
		t.Errorf("claude-<uid> 权限不是 0700 时不给目录，得到 %v", got)
	}
	// claude-<uid> 自己是符号链接：不认
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	other := CleanCwd(t.TempDir())
	if err := os.Symlink(base, filepath.Join(other, "claude-"+strconv.Itoa(uid))); err != nil {
		t.Fatal(err)
	}
	if got := scratchDirsUnder([]string{other}, uid, "sess-1"); got != nil {
		t.Errorf("claude-<uid> 是符号链接时不认，得到 %v", got)
	}
	// 会话目录本身是符号链接：不认
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(base, "-proj", "sess-3")); err != nil {
		t.Fatal(err)
	}
	if got := scratchDirsUnder([]string{root}, uid, "sess-3"); len(got) != 0 {
		t.Errorf("会话目录是符号链接时不认，得到 %v", got)
	}
}

// 守护进程把会话临时目录带给引擎：写作角色（上限项目内写）往自己的会话临时目录写不越界，自动放行；Codex 会话、别的会话的目录不算。
func TestRoleSessionScratchAllowed(t *testing.T) {
	root := CleanCwd(t.TempDir())
	uid := os.Geteuid()
	base := filepath.Join(root, "claude-"+strconv.Itoa(uid))
	sess := filepath.Join(base, "-proj", "s1")
	if err := os.MkdirAll(filepath.Join(sess, "scratchpad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	old := scratchRoots
	scratchRoots = func() []string { return []string{root} }
	t.Cleanup(func() { scratchRoots = old })

	env := startServer(t, LocalDecider{}, nil)
	rolesFor(t, env, "")
	target := filepath.Join(sess, "scratchpad", "a.txt")
	resp := send(t, env, permission(env.repo, "echo x > "+target))
	if resp.Decision != "allow" {
		t.Fatalf("写作角色写自己的会话临时目录应自动放行，得到 %+v", resp)
	}
	req := permission(env.repo, "echo x > "+target)
	req.Session.CLISessionID = "s2"
	if resp := send(t, env, req); resp.Decision == "allow" {
		t.Fatalf("别的会话的临时目录不算，得到 %+v", resp)
	}
	req = permission(env.repo, "echo x > "+target)
	req.Session.Tool = "codex"
	if resp := send(t, env, req); resp.Decision == "allow" {
		t.Fatalf("Codex 会话没有这样的目录，得到 %+v", resp)
	}
}
