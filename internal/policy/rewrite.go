package policy

import (
	"regexp"
	"strings"
	"unicode"
)

// 改写（v0.3.1）：判定前把 shell 命令换成一份语义等价、扫描器看得懂的文本，免得“其实算得清”的写法被当成看不清：
//   - heredoc 换成同内容的 here-string（见 rewriteHeredocs）：扫描器不再在 << 处停下，正文按数据看，喂给谁另判（见 feedsData）；
//   - 同一条命令里字面量赋值的变量换成值（见 trackVars）。
// 改写只在能证明等价时发生，拿不准就原样返回，判定退回 v0.3.0 的口径（整条看不清、cwd 算不清）。
// 有角色的会话全部判定用改写后的文本；没有角色的会话只有“触及 Railse 配置”这一项用它（见 Engine.evaluate）。

// prepareShell 依次做 heredoc 与变量的改写。heredoc 拆不清时连变量也不跟踪：词法器不认得 heredoc 正文。
func prepareShell(cmd, home string) string {
	out, ok := rewriteHeredocs(cmd)
	if !ok {
		return cmd
	}
	return trackVars(out, home)
}

// heredoc 词法器的上下文：shell 语法（顶层与 $(…)、<(…)、>( … ) 内部）、双引号、反引号。单引号与 $'…' 一次跳过，不入栈。
const (
	lexShell = iota
	lexDouble
	lexBacktick
)

type lexFrame struct {
	kind   int
	parens int // shell 上下文里未闭合的裸括号层数（命令替换内部的 case、子 shell）
}

// heredocOp 是一个等正文的 heredoc：定界符、是否带引号、是否 <<-，替换内容在输出里的位置，声明时的上下文层数。
type heredocOp struct {
	delim  string
	quoted bool
	dash   bool
	part   int
	level  int
}

// rewriteHeredocs 把引号外的 heredoc（<<、<<-，不是 <<<）换成同内容的 here-string：定界符带引号的正文是字面量，
// 换成单引号的 <<< '正文'；不带引号的正文会做变量与命令替换，换成双引号的 <<< "正文"，其中的 $(…)、反引号原样保留，
// 其余按双引号的转义规则改写，展开结果逐字节相同（见 renderHeredoc）。here-string 比 heredoc 多一个换行，只差在数据上。
// ok 为假时原样返回：没闭合、定界符为空、出现在反引号里、正文跨了上下文层（$(cat <<E) 不换行就闭合）、
// 引号没闭合，这些按 v0.3.0 整条看不清处理。没有 heredoc 时原样返回、ok 为真。
func rewriteHeredocs(cmd string) (string, bool) {
	if !strings.Contains(cmd, "<<") {
		return cmd, true
	}
	r := []rune(cmd)
	n := len(r)
	var parts []string
	var b strings.Builder
	stack := []lexFrame{{kind: lexShell}}
	var pending []heredocOp
	var docs []heredocOp
	found := false
	at := func(i int) rune {
		if i < n {
			return r[i]
		}
		return 0
	}
	fail := func() (string, bool) { return cmd, false }
	wordStart := func(i int) bool {
		if i == 0 {
			return true
		}
		return strings.ContainsRune(" \t\n;&|()<>", r[i-1])
	}
	for i := 0; i < n; i++ {
		c := r[i]
		top := &stack[len(stack)-1]
		switch top.kind {
		case lexDouble:
			switch {
			case c == '\\' && i+1 < n:
				b.WriteRune(c)
				b.WriteRune(r[i+1])
				i++
			case c == '"':
				stack = stack[:len(stack)-1]
				b.WriteRune(c)
			case c == '$' && at(i+1) == '(':
				stack = append(stack, lexFrame{kind: lexShell})
				b.WriteString("$(")
				i++
			case c == '`':
				stack = append(stack, lexFrame{kind: lexBacktick})
				b.WriteRune(c)
			default:
				b.WriteRune(c)
			}
			continue
		case lexBacktick:
			switch {
			case c == '\\' && i+1 < n:
				b.WriteRune(c)
				b.WriteRune(r[i+1])
				i++
				continue
			case c == '`':
				stack = stack[:len(stack)-1]
				b.WriteRune(c)
				continue
			case c == '<' && at(i+1) == '<' && at(i+2) != '<':
				return fail() // 反引号里的 heredoc：转义规则不同，不改写
			}
			// 其余按 shell 语法处理（引号、$(…)）
		}
		switch {
		case c == '\\' && i+1 < n:
			b.WriteRune(c)
			b.WriteRune(r[i+1])
			i++
		case c == '\'':
			j := indexRune(r, i+1, '\'')
			if j < 0 {
				return fail()
			}
			b.WriteString(string(r[i : j+1]))
			i = j
		case c == '$' && at(i+1) == '\'':
			j := i + 2
			for j < n && r[j] != '\'' {
				if r[j] == '\\' {
					j++
				}
				j++
			}
			if j >= n {
				return fail()
			}
			b.WriteString(string(r[i : j+1]))
			i = j
		case c == '"':
			stack = append(stack, lexFrame{kind: lexDouble})
			b.WriteRune(c)
		case c == '`' && top.kind != lexBacktick:
			stack = append(stack, lexFrame{kind: lexBacktick})
			b.WriteRune(c)
		case at(i+1) == '(' && (c == '$' || c == '<' || c == '>'):
			stack = append(stack, lexFrame{kind: lexShell})
			b.WriteRune(c)
			b.WriteRune('(')
			i++
		case c == '(' && top.kind == lexShell:
			top.parens++
			b.WriteRune(c)
		case c == ')' && top.kind == lexShell:
			switch {
			case top.parens > 0:
				top.parens--
			case len(stack) > 1:
				for _, p := range pending {
					if p.level >= len(stack) {
						return fail() // 正文还没读到，替换就闭合了
					}
				}
				stack = stack[:len(stack)-1]
			}
			b.WriteRune(c)
		case c == '#' && wordStart(i):
			j := i
			for j < n && r[j] != '\n' {
				j++
			}
			b.WriteString(string(r[i:j]))
			i = j - 1
		case c == '<' && at(i+1) == '<' && at(i+2) == '<':
			b.WriteString("<<<")
			i += 2
		case c == '<' && at(i+1) == '<':
			op := heredocOp{level: len(stack)}
			j := i + 2
			if at(j) == '-' {
				op.dash = true
				j++
			}
			for at(j) == ' ' || at(j) == '\t' {
				j++
			}
			var d strings.Builder
			for j < n && !strings.ContainsRune(" \t\n;&|<>()", r[j]) {
				switch r[j] {
				case '\'', '"':
					k := indexRune(r, j+1, r[j])
					if k < 0 {
						return fail()
					}
					inner := string(r[j+1 : k])
					// 双引号里 shell 还会处理 \\、\"、\$、\`：定界符 "E\\OF" 实际是 E\OF。这里不做这层去转义，
					// 含反斜杠、$、反引号的一律不改写（按 v0.3.0 整条看不清），免得认错定界符、把真正执行的命令吞进“正文”
					if r[j] == '"' && strings.ContainsAny(inner, "\\$`") {
						return fail()
					}
					d.WriteString(inner)
					op.quoted = true
					j = k + 1
				case '\\':
					if j+1 >= n {
						return fail()
					}
					d.WriteRune(r[j+1])
					op.quoted = true
					j += 2
				default:
					d.WriteRune(r[j])
					j++
				}
			}
			op.delim = d.String()
			if op.delim == "" || strings.ContainsAny(op.delim, "\n\r") {
				return fail()
			}
			parts = append(parts, b.String())
			b.Reset()
			op.part = len(parts)
			parts = append(parts, "") // 读到正文后填
			pending = append(pending, op)
			found = true
			i = j - 1
		case c == '\n':
			b.WriteRune(c)
			if len(pending) == 0 {
				continue
			}
			pos := i + 1
			for k := range pending {
				if pending[k].level != len(stack) {
					return fail()
				}
				body, next, ok := readHeredocBody(r, pos, pending[k].delim, pending[k].dash)
				if !ok {
					return fail()
				}
				pending[k].delim = body // 复用字段存正文
				docs = append(docs, pending[k])
				pos = next
			}
			pending = nil
			i = pos - 1
		default:
			b.WriteRune(c)
		}
	}
	if len(pending) > 0 || len(stack) != 1 {
		return fail()
	}
	if !found {
		return cmd, true
	}
	parts = append(parts, b.String())
	for _, d := range docs {
		s, ok := renderHeredoc(d.delim, d.quoted)
		if !ok {
			return fail()
		}
		parts[d.part] = "<<< " + s
	}
	return strings.Join(parts, ""), true
}

// readHeredocBody 从 r[pos] 起逐行读正文，直到一行（<<- 时去掉行首制表符后）等于定界符；返回正文（不含末尾换行）与
// 定界符行之后的位置。读到结尾还没遇到定界符时 ok 为假（bash 会读到文件尾并告警，这里不猜）。
func readHeredocBody(r []rune, pos int, delim string, dash bool) (string, int, bool) {
	n := len(r)
	var lines []string
	for pos <= n {
		end := pos
		for end < n && r[end] != '\n' {
			end++
		}
		line := string(r[pos:end])
		if dash {
			line = strings.TrimLeft(line, "\t")
		}
		if line == delim {
			next := end + 1
			if next > n {
				next = n
			}
			return strings.Join(lines, "\n"), next, true
		}
		if end >= n {
			return "", 0, false
		}
		lines = append(lines, line)
		pos = end + 1
	}
	return "", 0, false
}

// renderHeredoc 把正文写成 here-string 的词。带引号的：单引号包起来，正文里的 ' 写成 '\”。不带引号的：双引号包起来，
// $(…)、反引号原样照抄（内部是 shell 语法）；之外 heredoc 与双引号的差别只有一处——双引号里 \ 还转义 "：
// 于是正文里的 " 写成 \"，正文里的 \"（heredoc 里是字面的反斜杠加引号）写成 \\\"，其余逐字照抄。替换没闭合时 ok 为假。
func renderHeredoc(body string, quoted bool) (string, bool) {
	if quoted {
		return "'" + strings.ReplaceAll(body, "'", `'\''`) + "'", true
	}
	r := []rune(body)
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '\\' && i+1 < len(r) && r[i+1] == '"':
			b.WriteString(`\\\"`)
			i++
		case c == '\\' && i+1 < len(r):
			b.WriteRune(c)
			b.WriteRune(r[i+1])
			i++
		case c == '"':
			b.WriteString(`\"`)
		case c == '$' && i+1 < len(r) && r[i+1] == '(':
			end := matchParen(r, i+1)
			if end < 0 {
				return "", false
			}
			inner := string(r[i : end+1])
			if strings.Contains(strings.ReplaceAll(inner, "<<<", ""), "<<") {
				return "", false // 替换里又有 heredoc：不再嵌套改写
			}
			b.WriteString(inner)
			i = end
		case c == '`':
			j := i + 1
			for j < len(r) && r[j] != '`' {
				if r[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(r) {
				return "", false
			}
			b.WriteString(string(r[i : j+1]))
			i = j
		default:
			b.WriteRune(c)
		}
	}
	b.WriteByte('"')
	return b.String(), true
}

// ---- 同一条命令里的变量跟踪 ----

var (
	// 出现就整条不跟踪的写法：具名描述符 {S}>f 会给 S 赋值；${S:=x}、${S=x} 会赋值（${…} 里有 = 一律算，宁严勿宽）
	varNamedFD     = regexp.MustCompile(`\{[A-Za-z_][A-Za-z0-9_]*\}[<>]`)
	varParamAssign = regexp.MustCompile(`\$\{[^}]*=`)
	// varAssignShape 粗略找出所有像赋值的地方（NAME= 或 NAME+=，前面不是名字字符或 $）：引号里、命令替换里、export 后面的都算
	varAssignShape = regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])([A-Za-z_][A-Za-z0-9_]*)\+?=`)
)

// 变量跟踪的工作量上限：段数与赋值形式数。超了整条不换（退回 0.3.0 的口径）：重算到不动点的每一轮都按段复制变量表，
// 一条 128 KiB 的命令塞几千个赋值能把一次判定拖到秒级。正常命令远在上限之内。
const (
	maxVarSegments = 256
	maxVarShapes   = 128
)

// varDisableWords 是能给当前 shell 的变量赋值、或让赋值语义算不清的命令（eval、source、trap DEBUG、read、declare -n 名字引用、
// 函数、别名等）：命令里出现任何一个（任何位置的词），整条不跟踪。
var varDisableWords = map[string]bool{
	"eval": true, "source": true, "trap": true, "read": true, "mapfile": true, "readarray": true, "getopts": true, "select": true,
	"coproc": true, "declare": true, "typeset": true, "local": true, "let": true, "readonly": true, "alias": true, "function": true,
	"unset": true, "wait": true, "builtin": true, "enable": true, "vared": true, "zparseopts": true,
}

// compound 关键字：开与闭影响“是不是顶层”；在里面的赋值有条件或会循环，不跟踪。
var (
	compoundOpen  = map[string]bool{"if": true, "while": true, "until": true, "for": true, "case": true, "select": true, "{": true, "repeat": true, "foreach": true}
	compoundClose = map[string]bool{"fi": true, "done": true, "esac": true, "}": true, "end": true}
	shellKeywords = map[string]bool{"then": true, "elif": true, "else": true, "do": true, "!": true, "[[": true, "]]": true, "time": true, "in": true}
)

// trackVars 把同一条命令里字面量赋值的变量在其后的使用处换成值，让 cd $S、"$S/x" 这类写法的目录与路径算得清。
// 拿不准就不换（见各条件），换不了的使用处原样留着，照旧按算不清处理。只换能证明等价的：
//   - 赋值：顶层、不在 if/for/while/case/{ 里、整段只有赋值、所在的与或链只由 && 连接且不放后台；值是安全字符（字母数字含中文、
//     _ . / @ % + : , -），可以整体加单引号或双引号，可以引用前面已跟踪的变量，开头可以是 ~、$HOME、${HOME}（家目录已知、命令里
//     没给 HOME 赋值）。安全字符里没有空白、通配、引号与 shell 元字符，换进任何上下文都不改变分词。受保护的名字（HOME、RAILSE_* 等，
//     见 isRailseEnvName）与 IFS 不跟踪。&& 链里非首位的赋值，链结束后不再算数（前面失败时它没执行）。
//   - 同一个名字在别处还有任何赋值形式（S=x cmd 的前缀赋值、export S=、then S=、子 shell、命令替换里）就整条不换这个名字；
//     命令里有能赋值或改语义的命令（varDisableWords、带 -v 的 printf、作为命令的 .）、反引号、裸括号、((、具名描述符、${…=…}、
//     IFS 赋值时整条不换。
//   - 使用处：$S 与 ${S}，不在单引号、$'…' 里，没被反斜杠转义；$S 后面是 [ : ( { 的（zsh 的下标与修饰符、花括号展开会改变边界）、
//     前面是 ~ 的不换。命令替换里的照样换（子 shell 继承当时的变量）。
func trackVars(cmd, home string) string {
	if !strings.Contains(cmd, "$") || strings.ContainsRune(cmd, '`') || strings.Contains(cmd, "((") ||
		varNamedFD.MatchString(cmd) || varParamAssign.MatchString(cmd) {
		return cmd
	}
	r := []rune(cmd)
	segs, _, heredoc := scanShell(r)
	if heredoc || len(segs) == 0 || len(segs) > maxVarSegments {
		return cmd
	}
	shapes := map[string]int{}
	matches := varAssignShape.FindAllStringSubmatch(cmd, maxVarShapes+1)
	if len(matches) > maxVarShapes {
		return cmd
	}
	for _, m := range matches {
		shapes[m[1]]++
	}
	if shapes["IFS"] > 0 {
		return cmd
	}
	for _, sc := range segs {
		argv := sc.seg.argv
		// for S in …：循环变量是赋值（zsh 可以一次写几个名字，到 in 为止）
		for i, w := range argv {
			if w != "for" && w != "foreach" {
				continue
			}
			for _, v := range argv[i+1:] {
				if v == "in" || v == ";" {
					break
				}
				shapes[v]++
			}
		}
		printf, dashV := false, false
		for i, w := range argv {
			if varDisableWords[w] {
				return cmd
			}
			if w == "printf" {
				printf = true
			}
			if strings.HasPrefix(w, "-v") {
				dashV = true
			}
			if w == "." && (i == 0 || shellKeywords[argv[i-1]] || compoundOpen[argv[i-1]]) {
				return cmd
			}
		}
		if printf && dashV {
			return cmd
		}
	}
	homeOK := home != "" && shapes["HOME"] == 0 && !strings.ContainsAny(home, " \t\n")
	// 失败的赋值（值不安全、引用了算不清的变量）让这个名字也进不可跟踪的集合，重算到不再变化
	poison := map[string]bool{}
	for {
		snaps, failed := varSnapshots(r, segs, shapes, poison, home, homeOK)
		grew := false
		for n := range failed {
			if !poison[n] {
				poison[n], grew = true, true
			}
		}
		if !grew { // 名字有限，每轮至少多一个，必然停下
			out := substituteVars(r, segs, snaps, cmd)
			// 替换之后才露出来的赋值命令（C=read; $C S <<< …）：上面按词查时它还是 $C，漏了，而它会把后面要换的变量改掉。
			// 换完再查一遍，查到就整条不换（命令名仍是 $C，按运行时才知道处理）
			if out != cmd && varsDisabledAfter(out) {
				return cmd
			}
			return out
		}
	}
}

// varsDisabledAfter 对替换后的命令重查一遍“能赋值或改语义的命令”（同 trackVars 开头那一轮：varDisableWords、带 -v 的 printf、
// 作为命令的 .），拆不清的也算。
func varsDisabledAfter(out string) bool {
	segs, _, heredoc := scanShell([]rune(out))
	if heredoc {
		return true
	}
	for _, sc := range segs {
		argv := sc.seg.argv
		printf, dashV := false, false
		for i, w := range argv {
			if varDisableWords[w] {
				return true
			}
			if w == "printf" {
				printf = true
			}
			if strings.HasPrefix(w, "-v") {
				dashV = true
			}
			if w == "." && (i == 0 || shellKeywords[argv[i-1]] || compoundOpen[argv[i-1]]) {
				return true
			}
		}
		if printf && dashV {
			return true
		}
	}
	return false
}

// varSnapshots 按段走一遍，返回每一段开始时可替换的变量（名字到值）；failed 是本该跟踪、但值或位置不合格的名字。
// 名字的赋值形式总数（shapes）多于跟踪到的赋值时，这个名字一律不换。
func varSnapshots(r []rune, segs []scanned, shapes map[string]int, poison map[string]bool, home string, homeOK bool) ([]map[string]string, map[string]bool) {
	snaps := make([]map[string]string, len(segs))
	failed := map[string]bool{}
	tracked := map[string]int{}
	cur := map[string]string{}
	depth := 0
	for a := 0; a < len(segs); {
		// 找出这条与或链 [a, b]：链内的分隔是 &&、||、|，链尾是 ;、换行、& 或结尾
		b := a
		pureAnd := true
		for ; b < len(segs)-1; b++ {
			k := sepKind(r, segs[b].end, segs[b+1].start)
			if k == "end" || k == "bg" {
				pureAnd = pureAnd && k != "bg"
				break
			}
			if k != "and" {
				pureAnd = false
			}
		}
		var cond []string
		for k := a; k <= b; k++ {
			snaps[k] = copyVars(cur)
			seg := segs[k].seg
			argv := seg.argv
			if len(argv) > 0 {
				switch {
				case compoundOpen[argv[0]]:
					depth++
				case compoundClose[argv[0]]:
					depth--
				}
			}
			if depth != 0 || !pureAnd || len(argv) == 0 || seg.subshell || len(seg.redirects) > 0 || len(seg.inputs) > 0 || len(seg.hereStrings) > 0 {
				continue
			}
			allAssign := true
			for _, w := range argv {
				if !isAssignWord(w) {
					allAssign = false
				}
			}
			if !allAssign {
				continue
			}
			fields := strings.Fields(string(r[segs[k].start:segs[k].end]))
			for i, w := range argv {
				name, _, _ := strings.Cut(w, "=")
				if len(fields) != len(argv) || strings.HasSuffix(name, "+") || isRailseEnvName(name) || name == "IFS" || poison[name] {
					failed[strings.TrimSuffix(name, "+")] = true
					delete(cur, name)
					continue
				}
				val, ok := assignValue(fields[i], name, cur, home, homeOK)
				if !ok {
					failed[name] = true
					delete(cur, name)
					continue
				}
				cur[name] = val
				tracked[name]++
				if k > a {
					cond = append(cond, name)
				}
			}
		}
		for _, n := range cond {
			delete(cur, n) // 链里前面失败时这条赋值没执行
		}
		// 放后台的链在子 shell 里跑，里面的赋值不影响后面：上面已按 pureAnd 为假不跟踪
		a = b + 1
	}
	for n, c := range shapes {
		if c > tracked[n] && !poison[n] && tracked[n] > 0 {
			failed[n] = true // 别处还有赋值：这个名字一律不换
		}
	}
	for _, s := range snaps {
		for n := range s {
			if shapes[n] > tracked[n] || poison[n] {
				delete(s, n)
			}
		}
	}
	return snaps, failed
}

// sepKind 判断两段之间的分隔：and（&&）、or（||）、pipe（| 与 |&）、bg（&）、end（;、换行、结尾）。注释与续行先去掉。
func sepKind(r []rune, from, to int) string {
	if from >= to {
		return "end"
	}
	var b strings.Builder
	text := strings.ReplaceAll(string(r[from:to]), "\\\n", "")
	for _, line := range strings.SplitAfter(text, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			nl := strings.HasSuffix(line, "\n")
			line = line[:i]
			if nl {
				line += "\n"
			}
		}
		b.WriteString(line)
	}
	t := b.String()
	switch {
	case strings.Contains(t, "&&"):
		return "and"
	case strings.Contains(t, "||"):
		return "or"
	case strings.Contains(t, "|"):
		return "pipe"
	case strings.Contains(t, "&"):
		return "bg"
	}
	return "end"
}

func copyVars(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// assignValue 解析一个原样的赋值词 NAME=VALUE 的值，见 trackVars 的条件；不合格时 ok 为假。
func assignValue(raw, name string, cur map[string]string, home string, homeOK bool) (string, bool) {
	v, ok := strings.CutPrefix(raw, name+"=")
	if !ok {
		return "", false
	}
	quote := byte(0)
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
		quote, v = v[0], v[1:len(v)-1]
	}
	if strings.ContainsAny(v, "'\"\\`") {
		return "", false
	}
	var b strings.Builder
	if quote == 0 && (v == "~" || strings.HasPrefix(v, "~/")) {
		if !homeOK {
			return "", false
		}
		b.WriteString(home)
		v = v[1:]
	}
	if quote == '\'' {
		if strings.ContainsAny(v, "$~") {
			return "", false
		}
		b.WriteString(v)
	} else {
		for i := 0; i < len(v); i++ {
			if v[i] != '$' {
				b.WriteByte(v[i])
				continue
			}
			ref, n := refName(v[i:])
			if ref == "" {
				return "", false
			}
			switch val, ok := cur[ref]; {
			case ref == "HOME" && homeOK:
				b.WriteString(home)
			case ok:
				b.WriteString(val)
			default:
				return "", false
			}
			i += n - 1
		}
	}
	out := b.String()
	if !safeValue(out) {
		return "", false
	}
	return out, true
}

// refName 认 s 开头的 $NAME 或 ${NAME}，返回名字与占的长度；带修饰符的 ${…} 与别的写法返回空。
func refName(s string) (string, int) {
	if strings.HasPrefix(s, "${") {
		end := strings.IndexByte(s, '}')
		if end < 0 || !validVarName(s[2:end]) {
			return "", 0
		}
		return s[2:end], end + 1
	}
	n := 1
	for n < len(s) && (s[n] == '_' || s[n] >= 'a' && s[n] <= 'z' || s[n] >= 'A' && s[n] <= 'Z' || n > 1 && s[n] >= '0' && s[n] <= '9') {
		n++
	}
	if n == 1 {
		return "", 0
	}
	return s[1:n], n
}

func validVarName(n string) bool {
	return n != "" && isEnvAssignment(n+"=")
}

// safeValue：值只含字母数字（含非 ASCII 的字母、数字与组合符号）与 _ . / @ % + : , -。
func safeValue(v string) bool {
	for _, c := range v {
		switch {
		case c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_./@%+:,-", c)):
		case c >= 128 && (unicode.IsLetter(c) || unicode.IsDigit(c) || unicode.IsMark(c)):
		default:
			return false
		}
	}
	return true
}

// substituteVars 按词法把使用处换成值；遇到顶层的裸括号（子 shell、函数定义）或引号没闭合，整条原样返回。
func substituteVars(r []rune, segs []scanned, snaps []map[string]string, orig string) string {
	any := false
	for _, s := range snaps {
		if len(s) > 0 {
			any = true
		}
	}
	if !any {
		return orig
	}
	segAt := func(pos int) map[string]string {
		for k := len(segs) - 1; k >= 0; k-- {
			if segs[k].start <= pos {
				if pos < segs[k].end {
					return snaps[k]
				}
				return nil
			}
		}
		return nil
	}
	n := len(r)
	var b strings.Builder
	stack := []lexFrame{{kind: lexShell}}
	for i := 0; i < n; i++ {
		c := r[i]
		top := &stack[len(stack)-1]
		if c == '$' && i+1 < n && (r[i+1] == '{' || r[i+1] == '_' || unicode.IsLetter(r[i+1]) && r[i+1] < 128) {
			name, ln := refName(string(r[i:min(n, i+260)]))
			after := rune(0)
			if i+ln < n {
				after = r[i+ln]
			}
			braced := r[i+1] == '{'
			if name != "" && (i == 0 || r[i-1] != '~') && (braced || !strings.ContainsRune("[:({", after)) {
				if val, ok := segAt(i)[name]; ok {
					b.WriteString(val)
					i += ln - 1
					continue
				}
			}
			if name != "" {
				b.WriteString(string(r[i : i+ln]))
				i += ln - 1
				continue
			}
		}
		if top.kind == lexDouble {
			switch {
			case c == '\\' && i+1 < n:
				b.WriteRune(c)
				b.WriteRune(r[i+1])
				i++
			case c == '"':
				stack = stack[:len(stack)-1]
				b.WriteRune(c)
			case c == '$' && i+1 < n && r[i+1] == '(':
				stack = append(stack, lexFrame{kind: lexShell})
				b.WriteString("$(")
				i++
			default:
				b.WriteRune(c)
			}
			continue
		}
		switch {
		case c == '\\' && i+1 < n:
			b.WriteRune(c)
			b.WriteRune(r[i+1])
			i++
		case c == '\'':
			j := indexRune(r, i+1, '\'')
			if j < 0 {
				return orig
			}
			b.WriteString(string(r[i : j+1]))
			i = j
		case c == '$' && i+1 < n && r[i+1] == '\'':
			j := i + 2
			for j < n && r[j] != '\'' {
				if r[j] == '\\' {
					j++
				}
				j++
			}
			if j >= n {
				return orig
			}
			b.WriteString(string(r[i : j+1]))
			i = j
		case c == '"':
			stack = append(stack, lexFrame{kind: lexDouble})
			b.WriteRune(c)
		case i+1 < n && r[i+1] == '(' && (c == '$' || c == '<' || c == '>'):
			stack = append(stack, lexFrame{kind: lexShell})
			b.WriteRune(c)
			b.WriteRune('(')
			i++
		case c == '(':
			if len(stack) == 1 {
				return orig // 顶层的裸括号：子 shell 或函数定义，作用域算不清
			}
			top.parens++
			b.WriteRune(c)
		case c == ')':
			switch {
			case len(stack) == 1:
				return orig
			case top.parens > 0:
				top.parens--
			default:
				stack = stack[:len(stack)-1]
			}
			b.WriteRune(c)
		case c == '#' && (i == 0 || strings.ContainsRune(" \t\n;&|", r[i-1])):
			j := i
			for j < n && r[j] != '\n' {
				j++
			}
			b.WriteString(string(r[i:j]))
			i = j - 1
		default:
			b.WriteRune(c)
		}
	}
	if len(stack) != 1 {
		return orig
	}
	return b.String()
}
