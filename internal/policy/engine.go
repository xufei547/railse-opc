package policy

import (
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/bmatcuk/doublestar/v4"
)

// Decision 是引擎对一条请求的结论。
type Decision struct {
	Action  Action   `json:"action"`
	Risk    Risk     `json:"risk"`
	RuleID  string   `json:"rule_id,omitempty"` // 命中的规则，默认决定时为空
	Reason  string   `json:"reason"`            // 给人看的依据
	Trigger *Trigger `json:"trigger,omitempty"` // 定级时起决定作用的那一处；read、write_in_project 为 nil
	// 角色（0.3 起，见 Context.Role）：Role 是会话角色名（未分配、角色文件有误时为空）；Forbidden 为真表示命中角色的禁用清单
	// （Action 为 deny）；BeyondRole 为真表示风险超出角色的上限（Action 为 ask），规则与限时放行都不适用，必须人来定。
	Role       string `json:"role,omitempty"`
	BeyondRole bool   `json:"beyond_role,omitempty"`
	Forbidden  bool   `json:"forbidden,omitempty"`
	// ControlPlane 为真表示请求读写 Railse 自己的配置（~/.railse、任何 .railse 目录、Context.ProtectedDirs）：限时放行不覆盖它，
	// 照常进人工决定路径。与角色无关，没有角色文件时也算（见 touchesControlPlane）。
	ControlPlane bool `json:"control_plane,omitempty"`
	// Unanalyzed 为真表示这是超过 MaxAnalyzedCommand 的 shell 命令，Railse 不解析它：有没有角色都必须人来定，任何放行规则、
	// 限时放行与暂停下的交回都不适用（守护进程与 ControlPlane 走同一组分支）。不依赖解析的 deny 仍会拒（见 cheapDenyMatch）。
	Unanalyzed bool `json:"unanalyzed,omitempty"`
}

// Engine 持有编译好的规则。规则在 NewEngine 之后不再改动，Evaluate 可并发调用；
// paused 用原子变量，SetPaused 可与 Evaluate 在不同 goroutine 并发调用。
type Engine struct {
	rules  []compiledRule
	paused atomic.Bool
}

type compiledRule struct {
	Rule
	re *regexp.Regexp
	// bad 只用于角色的禁用清单：条件编不了（绕过校验构造的角色），判定时当作命中，fail closed
	bad bool
}

// NewEngine 校验规则集并预编译正则。规则里的指针字段深拷贝，调用方之后改动规则集不影响引擎。
func NewEngine(rs RuleSet) (*Engine, error) {
	if err := rs.Validate(); err != nil {
		return nil, err
	}
	e := &Engine{}
	for _, r := range rs.Rules {
		if r.Enabled != nil {
			v := *r.Enabled
			r.Enabled = &v
		}
		if r.Match.Risk != nil {
			v := *r.Match.Risk
			r.Match.Risk = &v
		}
		cr := compiledRule{Rule: r}
		if r.Match.CommandRegex != "" {
			cr.re = regexp.MustCompile(r.Match.CommandRegex) // Validate 已保证可编译
		}
		e.rules = append(e.rules, cr)
	}
	return e, nil
}

// SetPaused 打开总开关后，除命中用户 deny 的请求外一切都 ask。
func (e *Engine) SetPaused(p bool) { e.paused.Store(p) }

func (e *Engine) Paused() bool { return e.paused.Load() }

// Evaluate 先定级，再按范围、条件、底线和优先级选出一条规则；没有则 ask。项目根太宽时按没有项目根处理（见 Context.Root），
// 范围是那个目录的规则也就不匹配。
//
// 有角色（Context.Role）时的顺序（设计 §3.2）：用户 deny > 角色的 forbid（deny）> 选中的规则是其余来源的 deny > 含无法检查的子命令
// （越界 ask）> ceiling（越界 ask）> 暂停 > 规则、底线、默认 ask。角色写了 dirs 而项目根不在其内时项目根按空处理（见 Context.Root），
// 写入一律 write_outside。
// 第三步只在按 betterRule 选出的那条规则本身是 deny（builtin、learned）且没暂停时成立：规格只写了“ceiling 压过规则”，但这时 deny
// 比越界的 ask 更严，不该被放宽。learned deny 输给命中的 user allow 是 0.2 的既定语义（见 betterRule），那时选中的是 allow，
// 照样按 ceiling 越界。
func (e *Engine) Evaluate(p Payload, ctx Context) Decision {
	d := e.evaluate(p, ctx)
	// 合并了上层会话的角色时，越界与禁用的理由注明继承自谁
	if (d.BeyondRole || d.Forbidden) && ctx.Role != nil {
		d.Reason += ctx.Role.inheritedSuffix()
	}
	return d
}

func (e *Engine) evaluate(p Payload, ctx Context) Decision {
	ctx = ctx.normalized()
	if tooLongToAnalyze(p) { // 超过分析上限：不改写、不做完整的规则匹配（要解析命令），也不看禁用清单，见 evaluateHuge
		risk, trig := ClassifyTrace(p, ctx)
		return e.evaluateHuge(p, ctx, risk, trig)
	}
	// 改写后的等价文本（见 prepareShell）：有角色时全部判定用它；没有角色时定级与规则匹配仍用原文（0.3.0 的语义不动），
	// 只有“触及 Railse 配置”看它——那一项是 0.3 新加的收紧，改写只把其实算得清的算清
	prepared := p
	if p.Type == PayloadShell {
		prepared.Command = prepareShell(p.Command, ctx.HomeDir)
	}
	an := p
	if ctx.Role != nil {
		an = prepared
	}
	risk, trig := ClassifyTrace(an, ctx)
	var best *compiledRule
	for i := range e.rules {
		r := &e.rules[i]
		if !r.IsEnabled() || !scopeMatches(r.Scope, ctx) || !matchRequest(r, an, risk, ctx) {
			continue
		}
		if r.Action == ActionAllow && !mayAllow(r, risk) {
			continue
		}
		if best == nil || betterRule(r, best) {
			best = r
		}
	}
	role := ctx.Role
	base := Decision{Risk: risk, Trigger: trig, ControlPlane: touchesControlPlane(prepared, ctx)}
	if role != nil {
		base.Role = role.Name
	}
	// 用户 deny 压过一切（角色、暂停）；它压过其余规则，命中时必是 best。
	if best != nil && best.userDeny() {
		return withRule(base, best)
	}
	if role != nil {
		f, opaque := role.forbidHit(an, risk, ctx)
		if f != nil {
			base.Action, base.Forbidden = ActionDeny, true
			base.Reason = "角色「" + role.Name + "」禁用：" + f.Match.Brief()
			return base
		}
		if best != nil && best.Action == ActionDeny && !e.paused.Load() {
			return withRule(base, best)
		}
		// 改 Railse 的角色或放行设置（嵌套起一个换了 RAILSE_ROLE 的 CLI 等）：任何角色都必须人来定
		// 原文与改写后的都看：改写只换变量的使用处、不删赋值，两边都看是多一道保险
		if p.Type == PayloadShell && (changesRailseEnv(p.Command) || changesRailseEnv(an.Command)) {
			base.Action, base.BeyondRole = ActionAsk, true
			if msg := role.Broken(); msg != "" {
				base.Reason = "roles.yaml 有误：" + msg + "；且试图更改 Railse 的角色或放行设置"
			} else {
				base.Reason = "超出角色「" + role.Name + "」的边界：试图更改 Railse 的角色或放行设置"
			}
			return base
		}
		// 命令里有解析不了的结构、角色又有按命令的禁用：看不见里面是不是禁用的命令，按越界问人（不直接拒，免得误伤）
		if opaque && role.hasCommandForbid() {
			base.Action, base.BeyondRole = ActionAsk, true
			base.Reason = "超出角色「" + role.Name + "」的边界：含无法检查的子命令"
			return base
		}
		if role.Ceiling != nil && risk > *role.Ceiling {
			base.Action, base.BeyondRole = ActionAsk, true
			if msg := role.Broken(); msg != "" {
				base.Reason = "roles.yaml 有误：" + msg
			} else {
				base.Reason = "超出角色「" + role.Name + "」的边界（上限 " + role.Ceiling.String() + "，这次是 " + risk.String() + "）"
			}
			return base
		}
	}
	// 暂停只停自动决定，命中的用户 deny 与角色的 forbid 仍然生效（上面已返回）。
	if e.paused.Load() {
		base.Action, base.Reason = ActionAsk, "自动审批已暂停"
		return base
	}
	// Railse 自己的配置不接受任何自动放行：内置、学来的、用户手写的（哪怕显式写了 risk: destructive）allow 都不适用，交人定；
	// 拒绝规则照常生效。限时放行由守护进程据 ControlPlane 跳过
	if base.ControlPlane && best != nil && best.Action == ActionAllow {
		base.Action, base.Reason = ActionAsk, reasonControlPlaneNoAllow
		return base
	}
	if best != nil {
		return withRule(base, best)
	}
	base.Action, base.Reason = ActionAsk, "无规则命中，按 "+risk.String()+" 默认询问"
	return base
}

// reasonControlPlaneNoAllow 是触及 Railse 自己的配置、规则本会放行却不放时的理由（固定句子，钩子 i18n.Lookup）。
const reasonControlPlaneNoAllow = "触及 Railse 自己的配置，不接受自动放行"

// ReasonUnanalyzed 是超长命令必须人来定的理由（固定句子，钩子按终端语言 i18n.Lookup）。
const ReasonUnanalyzed = "命令超过 128 KiB，Railse 不解析这么长的命令，必须你来定"

// evaluateHuge 给超过 MaxAnalyzedCommand 的 shell 命令下结论：不解析，一律必须人来定（Unanalyzed），有没有角色都一样；
// 但不依赖解析的 deny 规则照常拒（见 cheapDenyMatch），在被拒的命令后面垫一大段注释躲不开 deny git push 这类规则。
// 用户 deny 压过其余 deny；有角色时理由沿用“含无法检查的子命令”的越界说法，最终行为一样。
func (e *Engine) evaluateHuge(p Payload, ctx Context, risk Risk, trig *Trigger) Decision {
	base := Decision{Risk: risk, Trigger: trig, ControlPlane: touchesControlPlane(p, ctx), Unanalyzed: true}
	var best *compiledRule
	for i := range e.rules {
		r := &e.rules[i]
		if r.Action != ActionDeny || !r.IsEnabled() || !scopeMatches(r.Scope, ctx) || !cheapDenyMatch(r.Match, p, risk) {
			continue
		}
		if best == nil || betterRule(r, best) {
			best = r
		}
	}
	role := ctx.Role
	if role != nil {
		base.Role = role.Name
	}
	if best != nil {
		d := withRule(base, best)
		d.Unanalyzed = false // 已经拒了，不必再交人
		return d
	}
	base.Action, base.Reason = ActionAsk, ReasonUnanalyzed
	if role != nil {
		base.BeyondRole = true
		base.Reason = "超出角色「" + role.Name + "」的边界：含无法检查的子命令"
		if msg := role.Broken(); msg != "" {
			base.Reason = "roles.yaml 有误：" + msg
		}
	}
	return base
}

// cheapDenyMatch 是超长命令上 deny 规则的廉价匹配：只用不必解析命令的条件。payload、risk 照常比；command_prefix 拿去掉前导空白的
// 原始命令做字面前缀比较（按词边界）；带 command_regex、path_glob、domain、mcp_server、mcp_tool 的规则不匹配（要解析或要跑正则，
// 超长命令上不做），这些规则对超长命令不生效，交人去定。
func cheapDenyMatch(m Match, p Payload, risk Risk) bool {
	if m.CommandRegex != "" || m.PathGlob != "" || m.Domain != "" || m.MCPServer != "" || m.MCPTool != "" {
		return false
	}
	if m.Payload != "" && m.Payload != p.Type {
		return false
	}
	if m.Risk != nil && *m.Risk != risk {
		return false
	}
	if m.CommandPrefix != "" {
		cmd := strings.TrimLeft(p.Command, " \t\r\n")
		if !strings.HasPrefix(cmd, m.CommandPrefix) {
			return false
		}
		if rest := cmd[len(m.CommandPrefix):]; rest != "" && !strings.ContainsRune(" \t\r\n;&|", rune(rest[0])) {
			return false // 按词边界：git push 不命中 git pushx
		}
	}
	return true
}

// withRule 把命中的规则填进结论。
func withRule(d Decision, r *compiledRule) Decision {
	d.Action, d.RuleID, d.Reason = r.Action, r.ID, "命中规则 "+r.ID
	return d
}

// forbidHit 返回命中的第一条禁用（deny 语义，见 compileForbid），没有返回 nil。编不了的条件当作命中（fail closed）。
// shell 命令还逐条看命令替换、进程替换与 eval 里的命令（见 forbidCommands）；opaque 报告命令里有没有解析不了、可能藏着命令的结构。
func (r *Role) forbidHit(p Payload, risk Risk, ctx Context) (hit *compiledRule, opaque bool) {
	rules := r.forbidRules()
	cands := []Payload{p}
	if p.Type == PayloadShell {
		var cmds []string
		cmds, opaque = forbidCommands(p.Command)
		for _, c := range cmds {
			if c != p.Command {
				q := p
				q.Command = c
				cands = append(cands, q)
			}
		}
	}
	for i := range rules {
		f := &rules[i]
		if f.bad {
			return f, opaque
		}
		for _, q := range cands {
			if matchRequest(f, q, risk, ctx) {
				return f, opaque
			}
		}
	}
	return nil, opaque
}

// mayAllow 是底线：outward 只有 user 规则能放行；destructive 还要求规则显式写 risk: destructive。
func mayAllow(r *compiledRule, risk Risk) bool {
	switch {
	case risk >= RiskDestructive:
		return r.Source == SourceUser && r.Match.Risk != nil && *r.Match.Risk == RiskDestructive
	case risk >= RiskOutward:
		return r.Source == SourceUser
	default:
		return true
	}
}

func actionRank(a Action) int {
	switch a {
	case ActionDeny:
		return 3
	case ActionAllow:
		return 2
	default:
		return 1
	}
}

// betterRule 判断 a 是否比 b 更优先：用户的 deny 压一切；其次用户规则整体压内置和学来的规则；
// 同一层内范围更具体者优先，再按 deny > allow > ask。
// 注意：中枢把用户在审批时选的"记住拒绝"存成规则时必须用 source: user；存成 learned 的 deny
// 会输给任何命中的用户 allow（哪怕是很宽的一条），记住的拒绝就失效了。
func betterRule(a, b *compiledRule) bool {
	if ua, ub := a.userDeny(), b.userDeny(); ua != ub {
		return ua
	}
	if ua, ub := a.Source == SourceUser, b.Source == SourceUser; ua != ub {
		return ua
	}
	sa, sb := a.Scope.specificity(), b.Scope.specificity()
	if sa != sb {
		return sa > sb
	}
	return actionRank(a.Action) > actionRank(b.Action)
}

func (r *compiledRule) userDeny() bool { return r.Source == SourceUser && r.Action == ActionDeny }

func scopeMatches(s Scope, ctx Context) bool {
	switch {
	case s.Project != "":
		if ctx.ProjectRoot == "" {
			return false
		}
		pat := filepath.Clean(expandHome(s.Project, ctx.HomeDir))
		root := filepath.Clean(ctx.ProjectRoot)
		if pat == root {
			return true
		}
		ok, _ := doublestar.Match(pat, root)
		return ok
	case s.Machine != "":
		return s.Machine == ctx.MachineID
	default:
		return true
	}
}

func matchRequest(r *compiledRule, p Payload, risk Risk, ctx Context) bool {
	m := r.Match
	if m.Payload != "" && m.Payload != p.Type {
		return false
	}
	if m.Risk != nil && *m.Risk != risk {
		return false
	}
	cwd := p.Cwd
	if cwd == "" {
		cwd = ctx.ProjectRoot
	}
	// allow 规则要求每一段都命中；deny 与 ask 是收紧，任一段命中即可，且同时按归一化的命令比较。
	anySeg := r.Action != ActionAllow
	if m.CommandPrefix != "" {
		if p.Type != PayloadShell || !segmentsMatch(p.Command, anySeg, func(seg segment) bool {
			if segmentHasPrefix(seg, m.CommandPrefix) {
				return true
			}
			// deny 与 ask 还看穿 sudo、xargs、timeout 这类包装（见 peelWrappers）；allow 不看，sudo git push 不该被 git push 的放行放过
			if !anySeg {
				return false
			}
			if wordsHavePrefix(normalizedArgv(seg, cwd, ctx), m.CommandPrefix) {
				return true
			}
			// 每一层（包装与最内层）原样、归一化后都比一次：sudo、xargs、timeout、command 包着的照样命中（见 walkLayers）
			for _, l := range walkLayers(seg.argv, seg.argvFlags, cwd, false, ctx) {
				if wordsHavePrefix(l.argv, m.CommandPrefix) || wordsHavePrefix(normalizeLayer(l, ctx), m.CommandPrefix) {
					return true
				}
			}
			return false
		}) {
			return false
		}
	}
	if r.re != nil {
		if p.Type != PayloadShell || !segmentsMatch(p.Command, anySeg, func(seg segment) bool {
			if r.re.MatchString(seg.text) {
				return true
			}
			norm := normalizedArgv(seg, cwd, ctx)
			if anySeg && len(norm) > 0 && r.re.MatchString(strings.Join(norm, " ")) {
				return true
			}
			if !anySeg {
				return false
			}
			for _, l := range walkLayers(seg.argv, seg.argvFlags, cwd, false, ctx) {
				for _, w := range [][]string{l.argv, normalizeLayer(l, ctx)} {
					if len(w) > 0 && r.re.MatchString(strings.Join(w, " ")) {
						return true
					}
				}
			}
			return false
		}) {
			return false
		}
	}
	if m.PathGlob != "" {
		glob := expandHome(m.PathGlob, ctx.HomeDir)
		switch {
		case p.Type == PayloadFileWrite:
			if !globMatch(glob, resolvePath(p.Path, cwd, ctx.HomeDir), anySeg) {
				return false
			}
		case p.Type == PayloadShell && anySeg:
			// deny 与 ask 规则也看 shell 命令的写入目标
			if !slices.ContainsFunc(shellWriteTargets(p.Command, cwd, ctx), func(abs string) bool { return globMatch(glob, abs, true) }) {
				return false
			}
		default:
			return false
		}
	}
	if m.MCPServer != "" && (p.Type != PayloadMCP || p.Server != m.MCPServer) {
		return false
	}
	if m.MCPTool != "" && (p.Type != PayloadMCP || p.Tool != m.MCPTool) {
		return false
	}
	if m.Domain != "" {
		switch {
		case p.Type == PayloadNetwork:
			// deny 与 ask 宽松解析主机名，allow 严格解析
			if anySeg && !hostMatchesLenient(p.URL, m.Domain) || !anySeg && !hostMatches(p.URL, m.Domain) {
				return false
			}
		case p.Type == PayloadShell && anySeg:
			// deny 与 ask 规则也看 shell 命令里出现的 URL
			if !shellMentionsHost(p.Command, m.Domain) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// globMatch 判断绝对路径是否命中通配模式。fold 为 true 时与敏感路径表一样按 foldPath 折叠大小写，
// 近似 APFS 不区分大小写；deny 与 ask 规则折叠，allow 规则精确匹配。
func globMatch(pattern, abs string, fold bool) bool {
	if fold {
		pattern, abs = foldPath(pattern), foldPath(abs)
	}
	ok, _ := doublestar.Match(pattern, abs)
	return ok
}

// fetchCommands 的参数不带协议时也按 URL 理解（curl evil.com/x 默认走 http）。
var fetchCommands = []string{"curl", "wget"}

// fetchHostOptions 是 curl 带主机的选项：值按 : 拆开，每一段都当主机名看（--connect-to H1:P1:H2:P2、
// --resolve H:P:ADDR、-x/--proxy [协议://]H[:P]）。
var fetchHostOptions = []string{"--connect-to", "--resolve", "--proxy", "-x"}

// fetchHostValues 取出 curl、wget 参数里带主机的选项值：--opt value、--opt=value、-x value、-xvalue（含选项簇）。
func fetchHostValues(argv []string) []string {
	spec := outputOptions["curl"]
	withArg := spec.short + spec.taint + spec.shortArg // 带参数的短选项：簇里遇到就停
	var out []string
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		if strings.HasPrefix(a, "--") {
			name, val, hasVal := strings.Cut(a, "=")
			if !slices.Contains(fetchHostOptions, name) {
				continue
			}
			if hasVal {
				out = append(out, val)
			} else if i+1 < len(argv) {
				i++
				out = append(out, argv[i])
			}
			continue
		}
		if len(a) < 2 || a[0] != '-' {
			continue
		}
		for j := 1; j < len(a); j++ {
			if strings.IndexByte(withArg, a[j]) < 0 {
				continue
			}
			if a[j] == 'x' {
				if j+1 < len(a) {
					out = append(out, a[j+1:])
				} else if i+1 < len(argv) {
					i++
					out = append(out, argv[i])
				}
			} else if j+1 == len(a) {
				i++ // 其他带参数的短选项，参数是下一个词
			}
			break
		}
	}
	return out
}

// shellMentionsHost 判断命令（看穿 sh -c）里是否有词是主机名命中 domain 的 URL。
// 含 = 的词（--opt=value、VAR=value）也看 = 之后的部分；curl、wget 不带协议的操作数补上 http:// 再看。
func shellMentionsHost(command, domain string) bool {
	for _, seg := range effectiveSegments(command) {
		argv := stripWrappers(seg.argv)
		fetch := len(argv) > 0 && slices.Contains(fetchCommands, filepath.Base(argv[0]))
		for _, w := range seg.argv {
			cands := []string{w}
			if _, v, ok := strings.Cut(w, "="); ok {
				cands = append(cands, v)
			}
			for _, c := range cands {
				if hostMatchesLenient(c, domain) {
					return true
				}
				if fetch && !strings.HasPrefix(c, "-") && !strings.Contains(c, "://") && hostMatchesLenient("http://"+c, domain) {
					return true
				}
			}
		}
		if !fetch {
			continue
		}
		for _, v := range fetchHostValues(argv) {
			if hostMatchesLenient(v, domain) {
				return true
			}
			for _, part := range strings.Split(v, ":") {
				if part != "" && hostMatchesLenient("http://"+part, domain) {
					return true
				}
			}
		}
	}
	return false
}

// everySegmentHasPrefix 要求复合命令的每一段（剥掉包装后）都以 prefix 开头，按词边界比较，
// 且每一段都能放行（见 segmentAllowable）。
func everySegmentHasPrefix(command, prefix string) bool {
	return segmentsMatch(command, false, func(seg segment) bool { return segmentHasPrefix(seg, prefix) })
}

// segmentsMatch 按段匹配，pred 收到解析后的段（seg.text 是原文）。
// anySeg 为 true 时按 effectiveSegments 取段，看穿 sh -c 这类包装，任一段命中即可；
// 否则按 splitSegments 取段，不看穿包装，每一段都要命中且都能放行。
// 无法静态分析的命令 splitSegments 先返回整条，它的 subshell 为 true，于是按每段匹配时整条都不命中。
func segmentsMatch(command string, anySeg bool, pred func(seg segment) bool) bool {
	if anySeg {
		for _, seg := range effectiveSegments(command) {
			if pred(seg) {
				return true
			}
		}
		return false
	}
	segs := splitSegments(command)
	if len(segs) == 0 {
		return false
	}
	for _, s := range segs {
		seg := parseSegment(s)
		if !segmentAllowable(seg) || !pred(seg) {
			return false
		}
	}
	return true
}

// segmentHasPrefix 判断剥掉包装后的 argv 是否以 prefix 开头，按词边界比较。
func segmentHasPrefix(seg segment, prefix string) bool {
	return wordsHavePrefix(stripWrappers(seg.argv), prefix)
}

func wordsHavePrefix(words []string, prefix string) bool {
	joined := strings.Join(words, " ")
	return joined == prefix || strings.HasPrefix(joined, prefix+" ")
}

// normalizedArgv 返回 deny 与 ask 规则额外比较的归一化命令：剥掉包装，argv[0] 取 basename，
// 有全局选项表的命令（git、npm 等）再剥掉子命令前的全局选项，包管理器的子命令别名换成正式名。没有命令时返回 nil。
func normalizedArgv(seg segment, cwd string, ctx Context) []string {
	argv, flags := commandWords(seg)
	return normalizeWords(argv, flags, cwd, ctx)
}

// normalizeLayer 是一层的命令词归一化后的样子（见 normalizeWords），工作目录按这一层的；算不清时按空。
func normalizeLayer(l layer, ctx Context) []string {
	flags := l.flags
	if len(flags) != len(l.argv) {
		flags = make([]wordFlags, len(l.argv))
	}
	cwd := l.cwd
	if l.lost {
		cwd = ""
	}
	return normalizeWords(l.argv, flags, cwd, ctx)
}

// normalizeWords 是 normalizedArgv 的主体：argv[0] 取 basename，有全局选项表的命令剥掉子命令前的全局选项，子命令别名换成正式名。
func normalizeWords(argv []string, flags []wordFlags, cwd string, ctx Context) []string {
	if len(argv) == 0 {
		return nil
	}
	name := filepath.Base(argv[0])
	if spec, ok := leadingOptions[name]; ok {
		argv, _, _, _ = stripLeading(argv, flags, spec, cwd, ctx)
	}
	if alt, ok := canonicalSubcommand(name, argv); ok {
		argv = alt
	}
	return append([]string{name}, argv[1:]...)
}

// segmentAllowable 判断一段能否被 allow 规则按前缀或正则放行：不含无法静态分析的写法，
// 命令前没有注入型环境变量，命令的词里没有引号外的 glob 或 $ 展开，输出与输入重定向只指向无害伪设备。
func segmentAllowable(seg segment) bool {
	if seg.subshell {
		return false
	}
	argv, flags := commandWords(seg)
	if assignsInjectedEnv(seg.argv[:len(seg.argv)-len(argv)]) {
		return false
	}
	for _, f := range flags {
		if f.glob || f.expand {
			return false
		}
	}
	return harmlessTargets(seg.redirects, seg.redirectFlags) && harmlessTargets(seg.inputs, seg.inputFlags)
}

// harmlessTargets 判断重定向目标是否都是无害伪设备：不含引号外的 glob、$ 与 ~ 的字面绝对路径，清理后命中 harmlessDevice。
func harmlessTargets(targets []string, flags []wordFlags) bool {
	for i, t := range targets {
		f := flagAt(flags, i)
		if f.glob || f.expand || f.tilde || !filepath.IsAbs(t) || !harmlessDevice(filepath.Clean(t)) {
			return false
		}
	}
	return true
}

// hostMatches 严格解析 URL，判断主机名等于 domain 或是它的子域（见 hostIn）。
func hostMatches(rawURL, domain string) bool {
	host, _ := parseHost(rawURL)
	return hostIn(host, domain)
}

// hostMatchesLenient 供 deny 与 ask 规则用：严格解析（含解码后重试）失败时，宽松取出 authority
// （:// 之后到第一个 /、?、# 为止），把最后一个 @ 之后的部分和第一个反斜杠之前的部分都当主机名看，
// 例如 https://good.com\@evil.com/。allow 规则不用它。
func hostMatchesLenient(rawURL, domain string) bool {
	host, parsed := parseHost(rawURL)
	if parsed {
		return hostIn(host, domain)
	}
	_, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return false
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	afterAt := func(s string) string { return s[strings.LastIndex(s, "@")+1:] }
	beforeBackslash := func(s string) string {
		if i := strings.IndexByte(s, '\\'); i >= 0 {
			return s[:i]
		}
		return s
	}
	for _, c := range []string{afterAt(rest), beforeBackslash(rest), beforeBackslash(afterAt(rest)), afterAt(beforeBackslash(rest))} {
		if h, _, err := net.SplitHostPort(c); err == nil {
			c = h
		}
		if hostIn(c, domain) {
			return true
		}
	}
	return false
}

// parseHost 用 url.Parse 取主机名。Go 拒绝主机里的百分号编码（curl 会解码），解析失败时先整体解码再解析一次；
// parsed 为 false 表示两次都失败。
func parseHost(rawURL string) (host string, parsed bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		dec, derr := url.PathUnescape(rawURL)
		if derr != nil {
			return "", false
		}
		if u, err = url.Parse(dec); err != nil {
			return "", false
		}
	}
	return u.Hostname(), true
}

// hostIn 判断主机名等于 domain 或是它的子域，两边先按 normalizeHost 归一化。
func hostIn(host, domain string) bool {
	host, domain = normalizeHost(host), normalizeHost(domain)
	if host == "" || domain == "" {
		return false
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// normalizeHost 把全角 ASCII（U+FF01–U+FF5E）换成半角，把 U+3002、U+FF0E、U+FF61 换成点
// （IDNA 映射后它们就是同一个主机名），再转小写并去掉末尾一个点。
func normalizeHost(h string) string {
	h = strings.Map(func(r rune) rune {
		switch {
		case r == '\u3002' || r == '\uff0e' || r == '\uff61':
			return '.'
		case r >= '\uff01' && r <= '\uff5e':
			return r - 0xfee0
		}
		return r
	}, h)
	return strings.TrimSuffix(strings.ToLower(h), ".")
}
