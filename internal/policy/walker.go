package policy

import (
	"path/filepath"
	"slices"
	"strings"
)

// 统一的包装遍历器（收尾轮）：一条命令段按层剥开，每层产出这一层的包装、它带来的工作目录变化、它对环境变量的设置、删除、清空，
// 以及剥开后的内层，直到最内层；sh -c、eval 与命令替换展开出的内层命令接着用同一个遍历器，继承外层累积的工作目录与
// “工作目录已算不清”的状态。定级（classifySegment）、禁用与 deny 匹配（matchRequest、forbidCommands）、配置目录检查
// （touchesControlPlane）、环境变量检查（changesRailseEnv）全部用它，层与层之间的状态不再各剥各的、各丢各的。

// layer 是一条命令段剥开后的一层。wrapper 非空表示这一层是包装（basename），否则是最内层的命令。
type layer struct {
	argv     []string    // 这一层的词：包装层是包装名与它自己的选项，最内层是整条命令
	flags    []wordFlags // 与 argv 一一对应（env -S 拆出来的词没有引号信息，为零值）
	start    int         // argv 在原始 argv 里的起点；env -S 拆出来的为 -1
	wrapper  string
	cwd      string // 这一层运行时的工作目录
	lost     bool   // 工作目录已算不清（cd "$X"、env -C "$D" 之后）
	envSet   []string
	envUnset []string
	envClear bool // env -i、env -、exec -c：清空了环境
	opaque   bool // 带了认不出、或改根目录、写输出文件之类后果算不清的选项
	split    bool // 词来自 env -S 拆串
}

// maxLayers 是一条命令段剥包装的层数上限；超了最后一层按不透明处理。
const maxLayers = 32

// walkLayers 把 argv 一层层剥开。cwd、lost 是这一段开始时的工作目录状态。开头的环境变量赋值记在它们所修饰的那一层的 envSet。
func walkLayers(argv []string, flags []wordFlags, cwd string, lost bool, ctx Context) []layer {
	var out []layer
	start := 0
	split := false
	// flagAtIdx 是当前 argv 从第 i 个词起对应的标志；拆串出来的、或调用方没给标志的，是同样长度的零值
	flagAtIdx := func(i int) []wordFlags {
		if split || start < 0 || start+len(argv) > len(flags) {
			return make([]wordFlags, len(argv)-i)
		}
		return flags[start+i : start+len(argv)]
	}
	for len(out) < maxLayers {
		var sets []string
		for len(argv) > 0 && isAssignWord(argv[0]) {
			k, _, _ := strings.Cut(argv[0], "=")
			sets = append(sets, strings.TrimSuffix(k, "+"))
			argv = argv[1:]
			if !split {
				start++
			}
		}
		st := start
		if split {
			st = -1
		}
		if len(argv) == 0 {
			out = append(out, layer{start: st, cwd: cwd, lost: lost, envSet: sets, split: split})
			return out
		}
		name := filepath.Base(argv[0])
		spec, known := wrapperOptions[name]
		if !known || len(argv) == 1 {
			out = append(out, layer{argv: argv, flags: flagAtIdx(0), start: st, cwd: cwd, lost: lost, envSet: sets, split: split})
			return out
		}
		l := layer{start: st, wrapper: name, cwd: cwd, lost: lost, envSet: sets, split: split}
		rest := argv[1:]
		var chdir []string
		var splitWords []string
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			opt := rest[0]
			rest = rest[1:]
			if opt == "--" {
				break
			}
			if opt == "-" {
				if name == "env" {
					l.envClear = true // env - 等同 env -i
					continue
				}
				l.opaque = true
				continue
			}
			key, val, hasVal := strings.Cut(opt, "=")
			takes := slices.Contains(spec.args, key)
			if !takes && len(key) > 2 && key[1] != '-' && slices.Contains(spec.args, key[:2]) {
				key, val, hasVal, takes = key[:2], key[2:], true, true // -uNAME、-n5 这类连写
			}
			switch {
			case takes:
				if !hasVal && len(rest) > 0 {
					val, rest = rest[0], rest[1:]
				}
			case slices.Contains(spec.flags, key) && !hasVal:
			case spec.numeric && len(key) > 1 && strings.Trim(key[1:], "0123456789") == "":
			default:
				l.opaque = true // 认不出的选项：不知道它对内层做了什么
				continue
			}
			if slices.Contains(spec.opaque, key) {
				l.opaque = true
			}
			if slices.Contains(spec.chdir, key) {
				chdir = append(chdir, val)
			}
			switch {
			case name == "env" && (key == "-u" || key == "--unset"):
				l.envUnset = append(l.envUnset, val)
			case name == "env" && (key == "-i" || key == "--ignore-environment"):
				l.envClear = true
			case name == "exec" && key == "-c":
				l.envClear = true
			case name == "env" && (key == "-S" || key == "--split-string"):
				splitWords = parseSegment(val).argv
			}
		}
		if spec.durationArg && len(rest) > 0 {
			rest = rest[1:] // 时长
		}
		consumed := len(argv) - len(rest)
		l.argv, l.flags = argv[:consumed], flagAtIdx(0)[:consumed]
		out = append(out, l)
		for _, d := range chdir {
			if d == "" || unresolvable(d, ctx.HomeDir) {
				lost = true
				continue
			}
			cwd = resolvePath(d, cwd, ctx.HomeDir)
		}
		if splitWords != nil {
			rest = append(append([]string(nil), splitWords...), rest...)
			split = true
		}
		if !split {
			start += consumed
		}
		if len(rest) == 0 {
			return out // 只有包装自己（env、env -u X 打印环境）：包装层就是最后一层
		}
		argv = rest
	}
	if len(out) > 0 {
		out[len(out)-1].opaque = true
	}
	return out
}

// isAssignWord 认命令前的赋值：NAME=value 与追加的 NAME+=value。
func isAssignWord(w string) bool {
	if isEnvAssignment(w) {
		return true
	}
	k, v, ok := strings.Cut(w, "+=")
	return ok && isEnvAssignment(k+"="+v)
}

// innermost 是最后一层（最内层的命令，或只有包装自己时的包装层）。
func innermost(ls []layer) layer { return ls[len(ls)-1] }

// stripWrappers 去掉开头的环境变量赋值和不影响定级的包装（env、time、nohup、nice、caffeinate，按 basename 认），连同它们的选项；
// 遇到自有档位的包装（sudo、xargs、timeout、command、exec 等，见 deepWrappers）或最内层命令就停，返回原始 argv 的后缀
// （commandWords 靠这一点对齐标志）。只剩一个 token 时不再剥。包装的副作用与更里面的层见 walkLayers。
func stripWrappers(argv []string) []string {
	if len(argv) <= 1 {
		return argv
	}
	for _, l := range walkLayers(argv, nil, "", false, Context{}) {
		if l.start < 0 {
			break // env -S 拆出来的词不是原始 argv 的后缀：停在拆串之前
		}
		if l.wrapper == "" || deepWrappers[l.wrapper] {
			if l.start >= len(argv) {
				return argv[len(argv)-1:]
			}
			return argv[l.start:]
		}
	}
	// 拆串或层数超限：退回只剥开头的赋值
	i := 0
	for i < len(argv)-1 && isEnvAssignment(argv[i]) {
		i++
	}
	return argv[i:]
}

// wrapperRisk 是包装层自身的风险：sudo、doas 是 destructive，其余自有档位的包装（xargs、timeout、command、exec）按命令表
// （不在表里的是 unknown），不影响定级的包装（env、nice 等）是 read；带了算不清后果的选项的至少 unknown。
func wrapperRisk(l layer, ctx Context) Risk {
	r := RiskRead
	switch {
	case l.wrapper == "sudo" || l.wrapper == "doas":
		r = RiskDestructive
	case deepWrappers[l.wrapper]:
		r = classifyArgv([]string{l.wrapper}, []wordFlags{{}}, l.cwd, ctx)
	}
	if l.opaque || l.split {
		r = maxRisk(r, RiskUnknown)
	}
	return r
}

// view 是 shellViews 看到的一条命令段：它的各层，以及这一段开始时（重定向由外层 shell 在这里做）的工作目录状态。
type view struct {
	seg    segment
	layers []layer
	cwd    string
	lost   bool
	// pipedScript 为真表示这一段接在管道后面、从标准输入读脚本来执行（cat x | sh）：管道前送来的内容就是代码
	pipedScript bool
}

// dataConsumers 是只把标准输入当数据读、不当代码执行的命令（按 basename）：here-string（含改写来的 heredoc）喂给它们时，
// 内容是数据，不必看清。不在表里的一律按会执行处理（解释器、shell、psql、未知命令都是），拿不准就当会执行。
// gh 读标准输入只当正文、请求体；git 只认读标准输入当文本的几个子命令（gitDataSubcommands）：git apply、git am 读的是补丁，
// 补丁里写哪个文件 Railse 看不见，不能当数据。read、mapfile 只是赋值（之后拿变量当命令名另有不透明规则，见 shellViews）。
var dataConsumers = map[string]bool{
	"cat": true, "tee": true, "head": true, "tail": true, "wc": true, "sort": true, "uniq": true, "tr": true, "cut": true,
	"paste": true, "fold": true, "fmt": true, "nl": true, "column": true, "rev": true, "grep": true, "egrep": true, "fgrep": true,
	"jq": true, "base64": true, "xxd": true, "od": true, "hexdump": true, "md5": true, "md5sum": true, "shasum": true,
	"sha1sum": true, "sha256sum": true, "sha512sum": true, "iconv": true, "pbcopy": true, "diff": true, "cmp": true, "comm": true,
	"git": true, "gh": true, "read": true, "mapfile": true, "readarray": true, "true": true, ":": true,
}

// dynamicCommandName 报告命令名要到运行时才知道：含引号外的通配、命令替换的占位词，或去掉开头的 $HOME、${HOME} 之后还有展开。
func dynamicCommandName(w string, f wordFlags) bool {
	if f.glob || strings.Contains(w, subPlaceholder) {
		return true
	}
	rest, home := splitHome(w)
	if !home || strings.HasPrefix(w, "~") {
		rest = w
	}
	return f.expand && strings.Contains(rest, "$")
}

// feedsShell 报告这一段的最内层命令是 shell（标准输入就是 shell 命令）。
func feedsShell(ls []layer) bool {
	in := innermost(ls)
	return len(in.argv) > 0 && in.wrapper == "" && isShell(filepath.Base(in.argv[0]))
}

// gitDataSubcommands 是把标准输入只当文本读的 git 子命令（提交说明、标签说明、备注、待规整的文本、待查的路径）。
var gitDataSubcommands = map[string]bool{
	"commit": true, "tag": true, "notes": true, "stripspace": true, "patch-id": true, "interpret-trailers": true,
	"check-ignore": true, "check-attr": true, "hash-object": true,
}

// feedsData 报告这一段的标准输入只被当作数据：最内层命令在 dataConsumers 里，且没有哪一层是 xargs（它把标准输入当参数拼命令）。
// git 还要看子命令：紧跟在 git 后面的那个词在 gitDataSubcommands 里才算（前面带 -C 之类全局选项的认不出子命令，按不是数据）。
func feedsData(ls []layer) bool {
	in := innermost(ls)
	if len(in.argv) == 0 || in.wrapper != "" || !dataConsumers[filepath.Base(in.argv[0])] {
		return false
	}
	if filepath.Base(in.argv[0]) == "git" && (len(in.argv) < 2 || !gitDataSubcommands[in.argv[1]]) {
		return false
	}
	for _, l := range ls {
		if l.wrapper == "xargs" {
			return false
		}
	}
	return true
}

// feedsScriptInterpreter 报告这一段的 here-string（含改写来的 heredoc）喂给的是非 shell 的脚本解释器（scriptInterpreters：
// python3、node、perl、ruby、php）。它的正文不是 shell 语法，Railse 本来就看不进去，与 python3 -c "…"、python3 x.py 是同一件事：
// 那两种写法从 0.3.0 起就只按外层那一行定级（见 docs 的“不防什么”），单把 heredoc 这一种算成看不清，agent 换个写法就绕开，
// 换来的只是每次都要人点（作者机器的回放里占了剩下打扰的四成）。所以不算不透明。喂给 shell 的仍然算（正文就是命令）；
// 经 xargs 的、不在表里的命令（psql、未知工具）仍然算；管道喂进来的（curl … | python3）另按 pipedScript 判，不受这里影响。
func feedsScriptInterpreter(ls []layer) bool {
	in := innermost(ls)
	if len(in.argv) == 0 || in.wrapper != "" || !scriptInterpreters[filepath.Base(in.argv[0])] {
		return false
	}
	for _, l := range ls {
		if l.wrapper == "xargs" {
			return false
		}
	}
	return true
}

// shellViews 把整条 shell 命令展开成逐段、逐层的视图：外层（命令替换换成占位词）按段走、跟踪 cd；sh -c 的内联命令与 eval 的参数
// 按最内层当时的工作目录状态递归；命令替换、进程替换的内部按外层开始时的目录递归，外层改过目录时按算不清处理。
// texts 是参与禁用匹配的各条命令文本（外层、各层内联与替换的内部）。opaque 报告有解析不了、可能藏着命令的结构：heredoc、
// 喂给解释器的标准输入（here-string、管道进 sh）、
// 没闭合的引号或括号、裸括号、带转义的 $'…'、eval 与 sh -c 的参数含变量或通配、env -S 拆串、包装带了算不清的选项、
// 层数或工作量超限。
func shellViews(command, cwd string, ctx Context) (views []view, texts []string, opaque bool) {
	work := 0
	var walk func(c, cwd string, lost bool, depth int)
	walk = func(c, cwd string, lost bool, depth int) {
		work += len(c)
		if depth > maxForbidDepth || work > maxForbidBytes || len(texts) >= maxForbidCmds {
			opaque = true
			return
		}
		outer, bodies, ok := extractSubstitutions(c)
		if !ok {
			opaque = true
		}
		texts = append(texts, outer)
		if _, op, heredoc := scanShell([]rune(outer)); op || heredoc {
			opaque = true
		}
		cur, curLost, changed := cwd, lost, false
		piped := pipedSegments(outer)
		segTexts := splitSegments(outer)
		// 每段之后的分隔：管道里的段与放后台的链在子 shell 里跑，里面的 cd 不改后面的目录。对不上（整条看不清时
		// splitSegments 会多给一条整句）就退回旧口径：cd 照样跟过去
		subshellCd := make([]bool, len(segTexts))
		ro := []rune(outer)
		{
			if ss, op, hd := scanShell(ro); !op && !hd && len(ss) == len(segTexts) {
				kinds := make([]string, len(ss))
				for i := range ss {
					kinds[i] = "end"
					if i+1 < len(ss) {
						kinds[i] = sepKind(ro, ss[i].end, ss[i+1].start)
					}
				}
				for i := range ss {
					j := i
					for j < len(ss)-1 && kinds[j] != "end" && kinds[j] != "bg" {
						j++
					}
					subshellCd[i] = kinds[i] == "pipe" || i > 0 && kinds[i-1] == "pipe" || kinds[j] == "bg"
				}
			}
		}
		// 命令替换按它所在那一段开始时的目录走：按占位词在各段里出现的次数对齐，对不上退回旧口径（外层改过目录就算不清）
		var bodyAt []view
		placeholders := 0
		for _, text := range segTexts {
			placeholders += strings.Count(text, subPlaceholder) + strings.Count(text, groupPlaceholder)
		}
		if placeholders == len(bodies) {
			bodyAt = make([]view, 0, len(bodies))
		}
		for si, text := range segTexts {
			if bodyAt != nil {
				for range strings.Count(text, subPlaceholder) + strings.Count(text, groupPlaceholder) {
					bodyAt = append(bodyAt, view{cwd: cur, lost: curLost})
				}
			}
			seg := parseSegment(text)
			ls := walkLayers(seg.argv, seg.argvFlags, cur, curLost, ctx)
			v := view{seg: seg, layers: ls, cwd: cur, lost: curLost, pipedScript: piped[text] && readsScriptFromStdin(seg)}
			views = append(views, v)
			for _, l := range ls {
				if l.opaque || l.split {
					opaque = true
				}
			}
			// 标准输入喂给会执行它的命令（bash <<< '…'、psql <<'EOF'、… | sh）：喂进去的代码看不见。喂给 python3、node 这类
			// 非 shell 的脚本解释器的不算（见 feedsScriptInterpreter）
			if v.pipedScript || len(seg.hereStrings) > 0 && !feedsData(ls) && !feedsScriptInterpreter(ls) {
				opaque = true
			}
			// 命令名来自展开、通配或命令替换（$X deploy、$(echo fly) deploy）：运行时才知道跑的是什么。开头的 $HOME 照常解析
			for _, l := range ls {
				if len(l.argv) > 0 && dynamicCommandName(l.argv[0], flagAt(l.flags, 0)) {
					opaque = true
				}
			}
			in := innermost(ls)
			if len(in.argv) > 0 {
				name := filepath.Base(in.argv[0])
				if name == "eval" || isShell(name) {
					for i := 1; i < len(in.argv); i++ {
						if f := flagAt(in.flags, i); f.expand || f.glob {
							opaque = true // 运行时才知道是什么命令
						}
					}
				}
				if isShell(name) {
					if depth >= maxShellNesting {
						opaque = true
					} else if call, ok := parseShellCall(name, in.argv); ok {
						for _, inline := range call.inline() {
							walk(inline, in.cwd, in.lost, depth+1)
						}
					}
				}
				if name == "eval" {
					args := in.argv[1:]
					if len(args) > 0 && args[0] == "--" {
						args = args[1:]
					}
					if len(args) > 0 {
						walk(strings.Join(args, " "), in.cwd, in.lost, depth+1)
					}
				}
			}
			next, ok := nextCwd(seg, cur, ctx)
			if !ok || next != cur && subshellCd[si] {
				curLost = true
			}
			if next != cur || !ok {
				changed = true
			}
			cur = next
		}
		for i, b := range bodies {
			if bodyAt != nil {
				walk(b, bodyAt[i].cwd, bodyAt[i].lost, depth+1)
				continue
			}
			walk(b, cwd, lost || changed, depth+1)
		}
	}
	walk(command, cwd, false, 0)
	return views, texts, opaque
}

// IsWrapperCommand 报告进程名是不是包装表里的启动器（env、timeout、nice、nohup、command、exec、sudo 等，按 basename 认）。
// 守护进程在祖先链里认会话的 CLI 时跳过它们：钩子经 timeout 10 railse hook … 起来时，最近的非 shell 进程是短命的启动器。
func IsWrapperCommand(name string) bool {
	_, ok := wrapperOptions[filepath.Base(name)]
	return ok
}
