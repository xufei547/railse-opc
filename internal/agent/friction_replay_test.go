package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/xufei547/railse-opc/internal/policy"
)

// 误报回放（v0.3.1）：把一份外部的审批样本逐条喂给引擎，按守护进程（handlePermission）的口径归类成“需要人点 / 自动放行 /
// 自动拒绝 / 交回 Claude 自己的流程”，再按理由聚合。样本与角色文件都在仓库外，不提交；没给就跳过，CI 上不跑。
//
//	RAILSE_FRICTION_CORPUS=/path/corpus.jsonl RAILSE_FRICTION_ROLES=/path/roles.yaml \
//	RAILSE_FRICTION_OUT=/path/out.jsonl go test ./internal/agent -run TestFrictionReplay -v
//
// 样本每行一个 JSON：cwd、role（会话当时绑定的角色名，空为未分配）、tool_name、payload（已脱敏的 policy.Payload）、source
// （pretooluse / permissionrequest）。只用这几个字段，审计里当时的结论不参与判定。
//
// 与真实守护进程的差别（都在报告里注明）：不看限时放行（样本里没有当时的放行表）、不看祖先链与继承、规则只用内置规则包；
// 项目根按本机现在的目录结构算（ResolveProjectRoot），守护进程目录按默认的 ~/.railse（只拼路径，不读它）。
// 会话临时目录按“任何会话”算（样本里没有会话 id），见 sessionScratchPatterns。

// replayRow 是样本的一行里回放要用的字段。
type replayRow struct {
	Cwd      string         `json:"cwd"`
	Role     string         `json:"role"`
	ToolName string         `json:"tool_name"`
	Payload  policy.Payload `json:"payload"`
	Source   string         `json:"source"`
	// 当时的结论来源与时间：只用来推断那一刻有没有生效的限时放行（decided_by 为 trust:<id> 的行），不参与判定
	DecidedBy string `json:"decided_by"`
	TS        string `json:"ts"`
}

// replayResult 是一行的回放结论，写进 RAILSE_FRICTION_OUT，前后两次比对用。
type replayResult struct {
	Line     int    `json:"line"`
	Source   string `json:"source"`
	Role     string `json:"role"`
	Category string `json:"category"` // human / allow / trust / deny / passthrough
	Risk     string `json:"risk"`
	Reason   string `json:"reason"`
	Beyond   bool   `json:"beyond,omitempty"`
	Control  bool   `json:"control,omitempty"`
	Trigger  string `json:"trigger,omitempty"` // 触发段与原因（只写进本地的输出文件，汇总里不出现）
}

// replayCategory 按 handlePermission 的分支把引擎结论归类（PreToolUse 来的；PermissionRequest 来的 ask 一律送人）。
func replayCategory(d policy.Decision, source string) string {
	switch d.Action {
	case policy.ActionAllow:
		return "allow"
	case policy.ActionDeny:
		return "deny"
	}
	if source != "pretooluse" {
		return "human"
	}
	if d.BeyondRole || d.ControlPlane || d.Unanalyzed || d.Risk >= policy.RiskOutward {
		return "human"
	}
	return "passthrough"
}

func TestFrictionReplay(t *testing.T) {
	corpus, rolesPath := os.Getenv("RAILSE_FRICTION_CORPUS"), os.Getenv("RAILSE_FRICTION_ROLES")
	if corpus == "" || rolesPath == "" {
		t.Skip("没给 RAILSE_FRICTION_CORPUS 与 RAILSE_FRICTION_ROLES，跳过回放")
	}
	f, err := os.Open(corpus)
	if err != nil {
		t.Skipf("样本读不了，跳过: %v", err)
	}
	defer f.Close()
	data, err := os.ReadFile(rolesPath)
	if err != nil {
		t.Skipf("角色文件读不了，跳过: %v", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	set, err := policy.ParseRoleSet(data)
	if err != nil {
		t.Fatal(err)
	}
	set.PrepareDirs(home, func(p string) string { return CleanCwd(p) }, true)
	eng, err := policy.NewEngine(policy.DefaultRuleSet())
	if err != nil {
		t.Fatal(err)
	}
	protected := []string{filepath.Join(home, ".railse")}
	roots := map[string]string{}

	var rows []replayRow
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var row replayRow
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			t.Fatalf("第 %d 行: %v", len(rows)+1, err)
		}
		rows = append(rows, row)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	rootOf := func(row replayRow) (string, string) {
		cwd := row.Payload.Cwd
		if cwd == "" {
			cwd = row.Cwd
		}
		cwd = CleanCwd(cwd)
		root, ok := roots[cwd]
		if !ok {
			root, _ = ResolveProjectRoot(cwd)
			roots[cwd] = root
		}
		return cwd, root
	}
	trusts := inferTrusts(rows, rootOf)

	var results []replayResult
	for i, row := range rows {
		p := row.Payload
		cwd, root := rootOf(row)
		p.Cwd = cwd
		ctx := policy.Context{ProjectRoot: root, HomeDir: home, ProtectedDirs: protected}
		if row.Role != "" {
			ctx.Role = set.Find(row.Role)
			if ctx.Role == nil {
				t.Fatalf("第 %d 行的角色 %q 不在角色文件里", i+1, row.Role)
			}
			replayRoleContext(&ctx)
		}
		d := eng.Evaluate(p, ctx)
		cat := replayCategory(d, row.Source)
		// 限时放行只改引擎定不了的那一档，越界、触及配置、超长不解析的不碰（同 handlePermission）
		if d.Action == policy.ActionAsk && !d.BeyondRole && !d.ControlPlane && !d.Unanalyzed && trusts.active(row, root) {
			cat = "trust"
		}
		results = append(results, replayResult{Line: i + 1, Source: row.Source, Role: row.Role, Category: cat,
			Risk: d.Risk.String(), Reason: d.Reason, Beyond: d.BeyondRole, Control: d.ControlPlane, Trigger: triggerText(d.Trigger)})
	}
	t.Log("\n" + replaySummary(results))
	if out := os.Getenv("RAILSE_FRICTION_OUT"); out != "" {
		var b strings.Builder
		for _, r := range results {
			j, _ := json.Marshal(r)
			b.Write(j)
			b.WriteByte('\n')
		}
		if err := os.WriteFile(out, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// replaySummary 按来源、类别与（需要人点的）理由聚合。理由里的角色名照原样，不含命令原文。
func replaySummary(rs []replayResult) string {
	var b strings.Builder
	for _, src := range []string{"pretooluse", "permissionrequest"} {
		cats := map[string]int{}
		reasons := map[string]int{}
		n := 0
		for _, r := range rs {
			if r.Source != src {
				continue
			}
			n++
			cats[r.Category]++
			if r.Category == "human" {
				reasons[fmt.Sprintf("%s [%s]", r.Reason, r.Risk)]++
			}
		}
		fmt.Fprintf(&b, "== %s：%d 条；需要人点 %d，自动放行 %d（其中限时放行 %d），自动拒绝 %d，交回 %d\n", src, n, cats["human"],
			cats["allow"]+cats["trust"], cats["trust"], cats["deny"], cats["passthrough"])
		keys := make([]string, 0, len(reasons))
		for k := range reasons {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if reasons[keys[i]] != reasons[keys[j]] {
				return reasons[keys[i]] > reasons[keys[j]]
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys {
			fmt.Fprintf(&b, "   %4d  %s\n", reasons[k], k)
		}
	}
	return b.String()
}

// replayRoleContext 补上守护进程给有角色的会话带的上下文：会话临时目录。样本里没有会话 id，按“本机现有的任何会话”近似
// （scratchDirsUnder 对每个会话 id 各找一次），比真实守护进程宽，只影响回放数字。
func replayRoleContext(ctx *policy.Context) { ctx.ScratchDirs = replayScratch() }

var replayScratch = sync.OnceValue(func() []string {
	var out []string
	for _, root := range scratchRoots() {
		base := filepath.Join(CleanCwd(root), "claude-"+strconv.Itoa(os.Geteuid()))
		sessions, _ := filepath.Glob(filepath.Join(base, "*", "*"))
		for _, s := range sessions {
			for _, d := range scratchDirsUnder(scratchRoots(), os.Geteuid(), filepath.Base(s)) {
				if !slices.Contains(out, d) {
					out = append(out, d)
				}
			}
		}
	}
	return out
})

// trustWindow 是样本里一次限时放行至少生效的时间段（按它放行的第一条到最后一条）与它覆盖的项目根。
type trustWindow struct {
	from, to string // RFC3339，同一时区，按字符串比
	roots    map[string]bool
}

type trustSet []trustWindow

// inferTrusts 从样本里按 decided_by 为 trust:<id> 的行推断当时生效的限时放行：同一个 id 的最早与最晚两条之间、
// 在它出现过的项目根里算生效。只是近似（会话范围的放行被放宽成项目范围），回放的“限时放行”一列据此。
func inferTrusts(rows []replayRow, rootOf func(replayRow) (string, string)) trustSet {
	byID := map[string]*trustWindow{}
	var order []string
	for _, r := range rows {
		id, ok := strings.CutPrefix(r.DecidedBy, "trust:")
		if !ok {
			continue
		}
		_, root := rootOf(r)
		w := byID[id]
		if w == nil {
			w = &trustWindow{from: r.TS, to: r.TS, roots: map[string]bool{}}
			byID[id] = w
			order = append(order, id)
		}
		w.from, w.to = min(w.from, r.TS), max(w.to, r.TS)
		w.roots[root] = true
	}
	out := make(trustSet, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out
}

// active 报告这一行的时刻、项目根上有没有推断出的放行。
func (ts trustSet) active(r replayRow, root string) bool {
	for _, w := range ts {
		if r.TS >= w.from && r.TS <= w.to && w.roots[root] {
			return true
		}
	}
	return false
}

func triggerText(t *policy.Trigger) string {
	if t == nil {
		return ""
	}
	return t.Why + "｜" + t.Segment
}
