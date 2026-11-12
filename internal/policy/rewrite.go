package policy

import "strings"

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
					d.WriteString(string(r[j+1 : k]))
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
			if op.delim == "" {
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

// renderHeredoc 把正文写成 here-string 的词。带引号的：单引号包起来，正文里的 ' 写成 '\''。不带引号的：双引号包起来，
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

// trackVars 见 Task 3；先原样返回。
func trackVars(cmd, home string) string { return cmd }
