package policy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// v0.3.1 降误报：每一类既有正向（常见写法不再误报）也有反向（对应的绕过写法仍被拦）。
// 角色“开发”：上限 network，按命令禁用 fly；“写作”：上限 write_in_project，按命令禁用 git push。

const frictionRoles = `
version: 1
roles:
  - name: 开发
    ceiling: network
    forbid:
      - {command_prefix: "fly"}
  - name: 运维
    ceiling: destructive
  - name: 写作
    ceiling: write_in_project
    forbid:
      - {command_prefix: "git push"}
  - name: 写作关临时
    ceiling: write_in_project
    temp: false
`

func frictionEval(t *testing.T, role, cmd string) Decision {
	t.Helper()
	return frictionEvalCtx(t, frictionCtx(t, role), cmd)
}

func frictionCtx(t *testing.T, role string) Context {
	t.Helper()
	rs, err := ParseRoleSet([]byte(frictionRoles))
	if err != nil {
		t.Fatal(err)
	}
	ctx := Context{ProjectRoot: roleHome + "/proj", HomeDir: roleHome}
	if role != "" {
		if ctx.Role = rs.Find(role); ctx.Role == nil {
			t.Fatalf("没有角色 %s", role)
		}
	}
	return ctx
}

func frictionEvalCtx(t *testing.T, ctx Context, cmd string) Decision {
	t.Helper()
	rs, err := ParseRuleSet([]byte(roleEngineRules))
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(rs)
	if err != nil {
		t.Fatal(err)
	}
	return e.Evaluate(shellAt(cmd), ctx)
}

// 不越界、不被禁用：只看角色边界，不看最后是放行还是交回。
func wantWithinRole(t *testing.T, role, cmd string) Decision {
	t.Helper()
	d := frictionEval(t, role, cmd)
	if d.BeyondRole || d.Forbidden {
		t.Errorf("%q 在角色 %s 下不该越界或被禁用，得到 %+v", cmd, role, d)
	}
	return d
}

// 越界问人或被禁用拒绝，二者之一。
func wantStopped(t *testing.T, role, cmd string) Decision {
	t.Helper()
	d := frictionEval(t, role, cmd)
	if !d.BeyondRole && !d.Forbidden {
		t.Errorf("%q 在角色 %s 下应当越界或被禁用，得到 %+v", cmd, role, d)
	}
	return d
}

func TestHeredocAsDataWithinRole(t *testing.T) {
	for _, cmd := range []string{
		"cat > notes.md <<'EOF'\nit's (fine) $(fly deploy) `fly x`\nEOF",
		"cat >> notes.md <<\"EOF\"\nline\nEOF",
		"cat <<\\EOF > notes.md\nline\nEOF",
		"cat <<-'EOF' > notes.md\n\tindented\n\tEOF",
		"git commit -F - <<'EOF'\nmsg with 'quote'\nEOF",
		"git commit -m \"$(cat <<'EOF'\nmsg (with) 'parens'\nEOF\n)\"",
		"cat > a.md <<'A' && cat > b.md <<'B'\none\nA\ntwo\nB",
		"cat > notes.md <<EOF\nhello $USER at $(date)\nEOF",
		"tee notes.md <<'EOF' >/dev/null\nx\nEOF",
		"echo $(cat <<'EOF'\n)\nEOF\n)",
		"cat > notes.md <<'EOF'\nDROP TABLE users; -- 文档里的例子\nEOF",
	} {
		d := wantWithinRole(t, "开发", cmd)
		if d.Risk > RiskUnknown {
			t.Errorf("%q 定级 %s，不该高于 unknown", cmd, d.Risk)
		}
	}
	// 项目内写文件：写作角色（上限 write_in_project）下按项目内写自动放行
	for _, cmd := range []string{
		"cat > notes.md <<'EOF'\nit's fine\nEOF",
		"cat >> notes.md <<'EOF'\n# 标题\n- (a) b\nEOF",
	} {
		d := wantWithinRole(t, "写作", cmd)
		if d.Action != ActionAllow || d.Risk != RiskWriteInProject {
			t.Errorf("%q 应按项目内写自动放行，得到 %+v", cmd, d)
		}
	}
}

func TestHeredocToInterpreterStillOpaque(t *testing.T) {
	for _, cmd := range []string{
		"bash <<'EOF'\nfly deploy\nEOF",
		"sh -s <<'EOF'\nfly deploy\nEOF",
		"psql <<'EOF'\n\\! fly deploy\nEOF",
		"xargs python3 <<'EOF'\nx.py\nEOF",
		// 双引号定界符里带反斜杠：shell 认的定界符是 E\OF，第二行就结束了，fly deploy 是真命令
		"cat <<\"E\\\\OF\"\nE\\OF\nfly deploy\nE\\\\OF",
		"cat <<\"$X\"\nx\n$X",
		// git apply、git am 读的是补丁：写哪个文件看不见，不算数据
		"git apply <<'EOF'\ndiff --git a/x b/x\nEOF",
		"git am <<'EOF'\nFrom: a\nEOF",
		"git -C . commit -F - <<'EOF'\nmsg\nEOF",
		// 命令名来自变量：替换后才看得出是 read，变量跟踪整条不换，命令名仍算运行时才知道
		"C=read; S=.; $C S <<< \"$HOME/.railse\"; cp x \"$S/roles.yaml\"",
		"cat <<'EOF' | python3\nimport os; os.system('fly deploy')\nEOF",
		"xargs fly <<'EOF'\ndeploy\nEOF",
		"cat <<'EOF' | bash\nfly deploy\nEOF",
		"unknowntool run <<'EOF'\nfly deploy\nEOF",
		"while read l; do echo $l; done <<'EOF'\nx\nEOF",
		// here-string 本来就有，同一条规则：喂给解释器的看不见
		"bash <<< 'fly deploy'",
		"echo 'fly deploy' | bash",
		"echo 'fly deploy' | sh -s",
		// 不带引号的 heredoc 会做命令替换：里面的命令参与禁用
		"cat > notes.md <<EOF\n$(fly deploy)\nEOF",
		"cat > notes.md <<EOF\n`fly deploy`\nEOF",
		"cat > notes.md <<EOF\n${X:-$(fly deploy)}\nEOF",
		"cat > notes.md <<EOF\n'$(fly deploy)'\nEOF",
		"cat > notes.md <<EOF\n\"$(fly deploy)\"\nEOF",
		// 没闭合、拆不清的仍按 v0.3.0：整条看不清
		"cat > notes.md <<'EOF'\nno end",
		"cat > notes.md <<''\nx\n\n",
		"echo `cat <<'EOF'\nx\nEOF\n`",
	} {
		wantStopped(t, "开发", cmd)
	}
	d := frictionEval(t, "开发", "cat > notes.md <<EOF\n$(fly deploy)\nEOF")
	if !d.Forbidden {
		t.Errorf("不带引号的 heredoc 里的 fly 应当命中禁用，得到 %+v", d)
	}
}

// 喂给非 shell 的脚本解释器的 heredoc 不算看不清：与 python3 -c、python3 x.py 同一口径，只按外层那一行定级。
func TestHeredocToScriptInterpreterNotOpaque(t *testing.T) {
	for _, cmd := range []string{
		"python3 - <<'EOF'\nimport os; os.system('fly deploy')\nEOF",
		"python3 <<'EOF'\nprint(1)\nEOF",
		"node <<'EOF'\nrequire('child_process').execSync('fly deploy')\nEOF",
		"ruby <<'EOF'\nputs 1\nEOF",
		"python3 -I - <<'EOF'\nprint(1)\nEOF",
	} {
		d := wantWithinRole(t, "开发", cmd)
		if d.Action == ActionAllow {
			t.Errorf("%q 不该被自动放行（只是不算越界），得到 %+v", cmd, d)
		}
	}
}

func TestRewriteHeredocs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"cat > f <<'EOF'\na'b\nEOF", "cat > f <<< 'a'\\''b'\n"},
		{"cat > f <<EOF\nx \"q\" \\\" $(date) `id`\nEOF\necho next", "cat > f <<< \"x \\\"q\\\" \\\\\\\" $(date) `id`\"\necho next"},
		{"cat <<-E\n\t\tx\n\tE", "cat <<< \"x\"\n"},
		{"echo a <<< b", "echo a <<< b"},
	}
	for _, c := range cases {
		got, ok := rewriteHeredocs(c.in)
		if !ok || got != c.want {
			t.Errorf("rewriteHeredocs(%q) = %q, %v；想要 %q", c.in, got, ok, c.want)
		}
	}
	for _, bad := range []string{"cat <<EOF\nx", "cat <<\nx", "echo $((1<<2))", "echo `cat <<E\nx\nE\n`", "cat <<''\nx\n\n"} {
		if got, ok := rewriteHeredocs(bad); ok || got != bad {
			t.Errorf("rewriteHeredocs(%q) 应当失败并原样返回，得到 %q, %v", bad, got, ok)
		}
	}
}

// 没有角色时 heredoc 的判定与 v0.3.0 相同（整条按 unknown），只有“触及配置”这一项看改写后的文本。
func TestHeredocNoRoleUnchanged(t *testing.T) {
	d := frictionEval(t, "", "cat > notes.md <<'EOF'\nx\nEOF")
	if d.Risk != RiskUnknown || d.Action != ActionAsk {
		t.Errorf("没有角色时 heredoc 写文件应仍按 unknown 询问，得到 %+v", d)
	}
	// 数据里提到 ~/.railse 不是触及配置；喂给解释器的才算
	if d := frictionEval(t, "", "cat > notes.md <<'EOF'\n改 ~/.railse/roles.yaml 的说明\nEOF"); d.ControlPlane {
		t.Errorf("heredoc 数据里提到 .railse 不该算触及配置，得到 %+v", d)
	}
	// 喂给 python3 的代码不看字面（0.3.0 起就看不见，见 docs/agent-local-loop.md）
	if d := frictionEval(t, "", "python3 - <<'EOF'\nopen('/Users/u/.railse/x')\nEOF"); d.ControlPlane {
		t.Errorf("python3 的 heredoc 不看字面，得到 %+v", d)
	}
	for _, cmd := range []string{
		"bash <<'EOF'\ncp x ~/.railse/roles.yaml\nEOF",
		"cat <<'EOF' | sh\ncp x ~/.railse/roles.yaml\nEOF",
		"bash <<< 'cp x ~/.railse/roles.yaml'",
	} {
		if d := frictionEval(t, "", cmd); !d.ControlPlane {
			t.Errorf("%q 喂给解释器的内容提到 .railse，应算触及配置，得到 %+v", cmd, d)
		}
	}
}

func TestTrackVars(t *testing.T) {
	home := roleHome
	same := func(in string) struct{ in, want string } { return struct{ in, want string }{in, in} }
	cases := []struct{ in, want string }{
		{"S=/a/b; cd $S; ls", "S=/a/b; cd /a/b; ls"},
		{`S=/a; grep x "$S/c.txt" ${S}/d`, `S=/a; grep x "/a/c.txt" /a/d`},
		{"P=~/proj; cd \"$P\" && make", "P=~/proj; cd \"" + home + "/proj\" && make"},
		{"S=$HOME/x T=$S/y; cd $T", "S=$HOME/x T=$S/y; cd " + home + "/x/y"},
		{"S='/a'; echo '$S' \"$S\" \\$S $(ls $S)", "S='/a'; echo '$S' \"/a\" \\$S $(ls /a)"},
		{"cd /x && S=/a && cd $S; ls $S", "cd /x && S=/a && cd /a; ls $S"},
		{"set -euo pipefail\nS=/a\ncd $S", "set -euo pipefail\nS=/a\ncd /a"},
		{"S=fly; $S deploy", "S=fly; fly deploy"},
		same("S=$(cat x); cd $S"),
		same("S=/a cmd; cd $S"),
		same("false || S=/a; cd $S"),
		same("a && S=/a; cd $S"),
		same("if x; then S=/a; fi; cd $S"),
		same("if x\nthen\nS=/a\nfi\ncd $S"),
		same("S=/a | cat; cd $S"),
		same("S=/a & cd $S"),
		same("(S=/a); cd $S"),
		same("S=/a; read S; cd $S"),
		same("S=/a; S=$(pwd); cd $S"),
		same("S='/a b'; cd $S"),
		same(`S="~/x"; cd $S`),
		same("S=/a; cd ${S:-/b}"),
		same("S=/a; cd $S:h"),
		same("S=/a; cd $S{1,2}"),
		same("S=/a; cd ~$S"),
		same("IFS=/; S=/a/b; cd $S"),
		same("S=/a; eval S=/b; cd $S"),
		same("S=/a; x=$((S=1)); cd $S"),
		same("S=/a; for S in /b; do :; done; cd $S"),
		same("S=/a; export S=/b; cd $S"),
		same("S=/a; cd `echo $S`"),
		same("HOME=/tmp/h; cd $HOME"),
		same("HOME=/tmp/h; S=~/x; cd $S"),
		same("RAILSE_ROLE=x; echo $RAILSE_ROLE"),
		same("S=a=b; $S"),
		same("S=/a; exec {S}>/dev/null; cd $S"),
	}
	for _, c := range cases {
		if got := trackVars(c.in, home); got != c.want {
			t.Errorf("trackVars(%q)\n  得到 %q\n  想要 %q", c.in, got, c.want)
		}
	}
}

func TestTrackedVarsInDecisions(t *testing.T) {
	// 正向：其实算得清的目录与路径
	for _, cmd := range []string{
		"S=/abs/x; cd $S; cat roles.yaml",
		"P=~/proj/sub; cd \"$P\" && cat roles.yaml",
		"S=/abs/x; T=$S/y; cd \"${T}\"; ls",
	} {
		if d := frictionEval(t, "开发", cmd); d.ControlPlane || d.BeyondRole {
			t.Errorf("%q 不该触及配置或越界，得到 %+v", cmd, d)
		}
	}
	// 变量拼出的路径参与定级（赋值段本身照旧按 unknown：PATH= 之类会改后面命令的解析）
	if d := frictionEval(t, "运维", `S=/Users/u/.ssh; cat "$S/id_rsa"`); d.Risk != RiskDestructive {
		t.Errorf("变量拼出的敏感路径应按 destructive，得到 %+v", d)
	}
	a, b := frictionEval(t, "开发", "D=build && rm -rf $D"), frictionEval(t, "开发", "rm -rf build")
	if a.Risk != b.Risk || a.Action != b.Action {
		t.Errorf("D=build && rm -rf $D 应与 rm -rf build 同结论：%+v / %+v", a, b)
	}
	// 反向：算不清的仍算不清（cwd 丢了，之后的相对路径算触及配置）
	for _, cmd := range []string{
		"S=$(cat x); cd $S; cat roles.yaml",
		"S=/a cmd; cd $S; cat roles.yaml",
		"false || S=/a; cd $S; cat roles.yaml",
		"if x; then S=/a; fi; cd $S; cat roles.yaml",
		"(S=/a); cd $S; cat roles.yaml",
		"S=/a; read S; cd $S; cat roles.yaml",
	} {
		for _, role := range []string{"开发", ""} {
			if d := frictionEval(t, role, cmd); !d.ControlPlane {
				t.Errorf("%q（角色 %q）cwd 算不清，应算触及配置，得到 %+v", cmd, role, d)
			}
		}
	}
	for _, cmd := range []string{"S=~/.railse; cp a $S/roles.yaml", "S=/Users/u/.railse; cat > $S/trusts.json"} {
		if d := frictionEval(t, "开发", cmd); !d.ControlPlane {
			t.Errorf("%q 应算触及配置，得到 %+v", cmd, d)
		}
	}
	for _, cmd := range []string{"HOME=/tmp/x claude", "HOME=/tmp/x; claude", "S=HOME; export $S=/tmp/x", "X=1; RAILSE_ROLE=运维; claude"} {
		if d := frictionEval(t, "开发", cmd); !d.BeyondRole {
			t.Errorf("%q 改受保护的环境变量，应越界，得到 %+v", cmd, d)
		}
	}
	if d := frictionEval(t, "开发", "S=fly; $S deploy"); !d.Forbidden {
		t.Errorf("S=fly; $S deploy 应命中禁用，得到 %+v", d)
	}
}

func TestWalkerPrecision(t *testing.T) {
	// 命令替换按它所在那一段开始时的目录走，不再因外层任何一处 cd 一律算不清
	for _, role := range []string{"", "开发"} {
		if d := frictionEval(t, role, "cd sub && X=go$(sed -n 1p go.mod) go version"); d.ControlPlane {
			t.Errorf("角色 %q：cd 之后的命令替换目录算得清，不该触及配置，得到 %+v", role, d)
		}
		if d := frictionEval(t, role, "cd \"$(mktemp -d)\" && cat roles.yaml"); !d.ControlPlane {
			t.Errorf("角色 %q：cd 到算不清的目录之后的相对路径应算触及配置，得到 %+v", role, d)
		}
	}
	// 管道里、后台的 cd 不改当前 shell 的目录（zsh 的管道末段例外）：按算不清，而不是跟过去
	for _, cmd := range []string{"cd /tmp | cat roles.yaml", "cd /tmp & cat roles.yaml", "ls | cd /tmp; cat roles.yaml", "cd /tmp && ls & cat roles.yaml"} {
		p := Payload{Type: PayloadShell, Command: cmd, Cwd: roleHome + "/.railse"}
		ctx := frictionCtx(t, "开发")
		rs, _ := ParseRuleSet([]byte(roleEngineRules))
		e, _ := NewEngine(rs)
		if d := e.Evaluate(p, ctx); !d.ControlPlane {
			t.Errorf("%q 在 ~/.railse 里执行，cat 读的是 ~/.railse/roles.yaml，应算触及配置，得到 %+v", cmd, d)
		}
	}
	// 命令名来自展开或命令替换：运行时才知道跑什么
	for _, cmd := range []string{"$(echo fly) deploy", "$X deploy", "\"$X\" deploy", "f*y deploy", "env $X deploy"} {
		wantStopped(t, "开发", cmd)
	}
	for _, cmd := range []string{"\"$HOME/bin/tool\" x", "~/bin/tool x", "./run.sh"} {
		wantWithinRole(t, "开发", cmd)
	}
}

const scratch = "/private/tmp/claude-501/-proj/sess-1"

func scratchEval(t *testing.T, role, cmd string) Decision {
	t.Helper()
	ctx := frictionCtx(t, role)
	ctx.ScratchDirs = []string{scratch}
	return frictionEvalCtx(t, ctx, cmd)
}

func TestSessionScratchIsInProjectForRoles(t *testing.T) {
	for _, cmd := range []string{
		"echo x > " + scratch + "/scratchpad/a.txt",
		"mkdir -p " + scratch + "/scratchpad/out",
		"cd " + scratch + "/scratchpad && touch a.txt",
		"S=" + scratch + "/scratchpad; cat > $S/r.md <<'EOF'\nnotes\nEOF",
	} {
		d := scratchEval(t, "写作", cmd)
		if d.BeyondRole || d.Risk != RiskWriteInProject {
			t.Errorf("%q 写会话临时目录，应按项目内写，得到 %+v", cmd, d)
		}
		if d := scratchEval(t, "写作关临时", cmd); !d.BeyondRole {
			t.Errorf("temp: false 时 %q 应越界，得到 %+v", cmd, d)
		}
		if d := scratchEval(t, "", cmd); d.Risk == RiskWriteInProject {
			t.Errorf("没有角色时 %q 不该按项目内写，得到 %+v", cmd, d)
		}
	}
	// 下载到会话临时目录：只是联网，不是往外发
	if d := scratchEval(t, "开发", "curl -s -o "+scratch+"/scratchpad/a.pdf https://example.com/a.pdf"); d.Risk != RiskNetwork || d.BeyondRole {
		t.Errorf("下载到会话临时目录应按 network，得到 %+v", d)
	}
	// 反向：别的会话的、临时目录别处的、里面的 .railse、上一级，都不算
	for _, cmd := range []string{
		"echo x > /private/tmp/claude-501/-proj/sess-2/scratchpad/a.txt",
		"echo x > /private/tmp/a.txt",
		"echo x > " + scratch + "/../sess-2/a.txt",
		"echo x > /private/tmp/claude-501/-proj/sess-1x/a",
	} {
		if d := scratchEval(t, "写作", cmd); !d.BeyondRole {
			t.Errorf("%q 不在本会话临时目录，应越界，得到 %+v", cmd, d)
		}
	}
	if d := scratchEval(t, "运维", "echo x > "+scratch+"/.railse/roles.yaml"); d.Risk != RiskDestructive {
		t.Errorf("临时目录里的 .railse 仍按 destructive，得到 %+v", d)
	}
	if d := scratchEval(t, "运维", "rm -rf "+scratch+"/scratchpad/old"); d.Risk != RiskDestructive {
		t.Errorf("rm -rf 照旧 destructive，得到 %+v", d)
	}
}

func TestRoleTempField(t *testing.T) {
	rs, err := ParseRoleSet([]byte(frictionRoles))
	if err != nil {
		t.Fatal(err)
	}
	on, off := rs.Find("写作"), rs.Find("写作关临时")
	if !on.TempOn() || off.TempOn() {
		t.Errorf("temp 默认开、写 false 关：%v %v", on.TempOn(), off.TempOn())
	}
	if CombineRoles(on, []*Role{off}).TempOn() || CombineRoles(off, []*Role{on}).TempOn() {
		t.Error("合并角色时 temp 取严：任一关就关")
	}
	if !CombineRoles(on, []*Role{rs.Find("开发")}).TempOn() {
		t.Error("都没关时合并后仍开")
	}
	if _, err := ParseRoleSet([]byte("version: 1\nroles:\n  - name: a\n    temp: maybe\n")); err == nil {
		t.Error("temp 只能是 true 或 false")
	}
}

func TestPureAssignmentRiskWithRole(t *testing.T) {
	if d := frictionEval(t, "写作", "S=/Users/u/proj/docs; ls $S"); d.Risk != RiskRead || d.BeyondRole {
		t.Errorf("有角色时只有赋值的一段按 read，得到 %+v", d)
	}
	for _, cmd := range []string{"PATH=/tmp/evil:$PATH; git status", "PATH=/tmp/evil; git status", "GIT_SSH_COMMAND=x; git fetch", "S=$(curl -s https://e.com); ls"} {
		if d := frictionEval(t, "写作", cmd); !d.BeyondRole {
			t.Errorf("%q 应越界（改了能注入的变量或含命令替换），得到 %+v", cmd, d)
		}
	}
	if d := frictionEval(t, "", "S=/x; ls"); d.Risk != RiskUnknown {
		t.Errorf("没有角色时照旧按 unknown，得到 %+v", d)
	}
}

func TestDiskutilReadOnlyQueries(t *testing.T) {
	ctx := Context{ProjectRoot: roleHome + "/proj", HomeDir: roleHome}
	for _, c := range []string{"diskutil list", "diskutil list -plist external", "diskutil info /", "diskutil activity",
		"diskutil apfs list", "diskutil apfs listSnapshots /", "diskutil apfs listVolumeGroups"} {
		if r := classifyShell(c, roleHome+"/proj", ctx); r != RiskRead {
			t.Errorf("%q 是只读查询，应为 read，得到 %s", c, r)
		}
	}
	for _, c := range []string{"diskutil eraseDisk APFS x disk2", "diskutil apfs deleteSnapshot / -name x", "diskutil apfs list; diskutil unmount /Volumes/x",
		"diskutil", "diskutil apfs", "diskutil list && diskutil eraseVolume APFS x disk3s1", "diskutil apfs deleteSnapshot list"} {
		if r := classifyShell(c, roleHome+"/proj", ctx); r != RiskDestructive {
			t.Errorf("%q 应仍为 destructive，得到 %s", c, r)
		}
	}
}

func TestSubshellGroupsSeenThrough(t *testing.T) {
	at := func(role, cwd, cmd string) Decision {
		t.Helper()
		ctx := frictionCtx(t, role)
		rs, _ := ParseRuleSet([]byte(roleEngineRules))
		e, _ := NewEngine(rs)
		return e.Evaluate(Payload{Type: PayloadShell, Command: cmd, Cwd: cwd}, ctx)
	}
	proj, rail := roleHome+"/proj", roleHome+"/.railse"
	for _, role := range []string{"", "开发"} {
		for _, cmd := range []string{"(cd sub && cat roles.yaml); cat go.mod", "make || (cd sub && make)", "(cd /tmp && ls) > out.txt"} {
			if d := at(role, proj, cmd); d.ControlPlane {
				t.Errorf("角色 %q：%q 子 shell 里的 cd 算得清，不该触及配置，得到 %+v", role, cmd, d)
			}
		}
		for _, cmd := range []string{"(cd /tmp && ls); cat roles.yaml", "(cd ~/.railse && cat roles.yaml)", "(cd \"$X\" && cat roles.yaml)"} {
			cwd := proj
			if cmd[1:3] == "cd" && cmd[4] == '/' {
				cwd = rail
			}
			if d := at(role, cwd, cmd); !d.ControlPlane {
				t.Errorf("角色 %q：%q（在 %s）应算触及配置，得到 %+v", role, cmd, cwd, d)
			}
		}
	}
	if d := frictionEval(t, "开发", "(cd sub && fly deploy)"); !d.Forbidden {
		t.Errorf("子 shell 里的 fly 应命中禁用，得到 %+v", d)
	}
	wantWithinRole(t, "开发", "(cd sub && make)")
	for _, cmd := range []string{"((x)); ls", "f() { ls; }; f", "a=(1 2); ls", "case $x in a) ls;; esac", "x=( $(ls) )"} {
		wantStopped(t, "开发", cmd)
	}
}

// 变量跟踪有工作量上限：段数或赋值形式太多时整条不换（退回 0.3.0 的口径），超长命令下判定也不能被拖慢。
func TestTrackVarsWorkCap(t *testing.T) {
	var b strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&b, "V%d=/a/%d; ", i, i)
	}
	b.WriteString("S=/x; cd $S")
	in := b.String()
	start := time.Now()
	if got := trackVars(in, roleHome); got != in {
		t.Errorf("段数超过上限时应原样返回")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("超过上限的命令应很快放弃，用了 %s", d)
	}
	// 上限之内照常换
	if got := trackVars("S=/x; cd $S", roleHome); got != "S=/x; cd /x" {
		t.Errorf("上限之内应照常替换，得到 %q", got)
	}
}
