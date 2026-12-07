package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xufei547/railse-opc/internal/proto"
)

// 会话临时目录（0.3.1 起）：有角色的会话往 CLI 自己的会话临时目录里读写，按项目内对待（policy.Context.ScratchDirs，角色可写
// temp: false 关掉）。只认 Claude Code 的 <临时目录>/claude-<uid>/<项目标识>/<会话 id>/（scratchpad、tasks、tool-results 都在下面），
// 不放开整个 /tmp：公共临时目录里别的用户能预先放符号链接，会话目录由 CLI 建、只有本用户能进。Codex、Gemini 没有这样的目录。

// scratchRoots 是要找的临时目录：/tmp 与它在 macOS 上的真实写法 /private/tmp，以及本进程的 os.TempDir()（macOS 的 $TMPDIR）。
// 测试会替换它。
var scratchRoots = func() []string { return []string{"/tmp", "/private/tmp", os.TempDir()} }

// sessionScratchDirs 返回会话的 CLI 自己的会话临时目录（原样与解析符号链接后的写法），找不到或核对不过返回 nil。
func sessionScratchDirs(sess proto.Session) []string {
	if !strings.EqualFold(sess.Tool, "claude") {
		return nil
	}
	return scratchDirsUnder(scratchRoots(), os.Geteuid(), sess.CLISessionID)
}

// scratchDirsUnder 在每个 root 下找 claude-<uid>/*/<sid>：会话 id 只能含字母数字、- 与 _（钩子带来的，不能让它当通配用）；
// claude-<uid> 必须是真目录（它自己不是符号链接）、归本用户、组与其他人没有任何权限；找到的会话目录也必须是真目录、归本用户。
// 没有 uid 的系统（uid < 0）返回 nil。
func scratchDirsUnder(roots []string, uid int, sid string) []string {
	if uid < 0 || !validScratchID(sid) {
		return nil
	}
	var out []string
	add := func(p string) {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	seen := map[string]bool{}
	for _, root := range roots {
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		base := filepath.Join(filepath.Clean(root), fmt.Sprintf("claude-%d", uid))
		real := CleanCwd(base)
		if seen[real] {
			// 同一个目录的另一种写法（/tmp 与 /private/tmp）：原样写法也要认，命令里两种都有人写
			for _, d := range out {
				if rest, ok := strings.CutPrefix(d, real+"/"); ok {
					add(filepath.Join(base, rest))
				}
			}
			continue
		}
		// claude-<uid> 自己不能是符号链接（别的用户可以抢先在 /tmp 里放一个指向我某个 0700 目录的链接）；它的上级可以是
		// （macOS 的 /tmp 链到 /private/tmp），Lstat 只不跟最后一段
		st, err := os.Lstat(base)
		if err != nil || !st.IsDir() || st.Mode().Perm()&0o077 != 0 || !ownedByMe(st) {
			continue
		}
		seen[real] = true
		projects, err := os.ReadDir(real)
		if err != nil {
			continue
		}
		for _, p := range projects {
			dir := filepath.Join(real, p.Name(), sid)
			st, err := os.Lstat(dir)
			if err != nil || !st.IsDir() || !ownedByMe(st) {
				continue
			}
			add(dir)
			add(filepath.Join(base, p.Name(), sid))
		}
	}
	return out
}

func validScratchID(sid string) bool {
	if sid == "" || len(sid) > 128 {
		return false
	}
	for _, c := range sid {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}
