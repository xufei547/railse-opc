# Railse OPC v0.3.1：降低角色判定的误报确认 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在不重新打开 v0.3 五轮安全审查堵上的洞的前提下，把有角色的会话里“其实算得清”的请求算清，降低需要人点的确认次数，交付可发版的 v0.3.1。

**Architecture:** 判定入口（`Engine.evaluate`）先把 shell 命令改写成一份**语义等价、更好分析**的文本（heredoc 换成同内容的 here-string、同一条命令里字面量赋值的变量换成值），有角色的会话全部判定用改写后的文本，没有角色的会话只有“触及 Railse 配置”这一项用它（单列说明）。另在包装遍历器里补上几处“看不见却当成看得见”的缺口（喂给解释器的标准输入、命令名来自展开），并让有角色的会话把自己 CLI 的会话临时目录算作项目内。改写只在能证明等价时发生，拿不准就原样返回，退回 v0.3.0 的判定。

**Tech Stack:** Go（`internal/policy` 纯函数、不做 IO；`internal/agent` 守护进程），`go test -race`，`make lint`，web 不动。

## Global Constraints

- 用户 deny > 角色 forbid > ceiling > 规则；ceiling 压过任何 allow 与限时放行。
- forbid 要看穿 `$(…)`、反引号、进程替换、`eval`、`sh -c`、包装命令（统一走 `internal/policy/walker.go`）；`eval "$X"`、`bash -c "$CMD"` 仍然越界。
- 触及 Railse 配置目录的请求不接受任何自动放行；`cd` 之后算不清目标的不走限时放行。
- 给 `RAILSE_*`、`HOME`、`XDG_*`、`CLAUDE_CONFIG_DIR`、`CODEX_HOME`、`GEMINI_*` 赋值、删除、清空的命令在有角色的会话里越界；变量跟踪不得让这类赋值漏检。
- 超过 128 KiB 的命令一律必须人来定（不改写、不解析）。
- 没有 `roles.yaml` 时的行为不变：`internal/policy/testdata/nofile_decisions_main.jsonl`、`internal/agent/testdata/nofile_responses_main.jsonl` 不变；确需改变的单列理由。
- `internal/policy` 不做 IO。
- 样本数据（`friction-corpus.jsonl`）不进仓库；测试与文档里的例子一律自己构造，不出现样本里的路径与命令原文。
- 提交信息、注释、文档用中文，注释写清为什么。
- 不合并、不推送、不打 tag、不装二进制、不读写真实的 `~/.railse`、`~/.claude` 等。

## 从样本里核实到的情况（基线，`TestFrictionReplay`）

PreToolUse 2911 条（PermissionRequest 182 条是同一次打扰在手机那一路的重复，单列）：需要人点 292，其中

| 理由 | 条数 | 归因 |
|---|---|---|
| 含无法检查的子命令（开发） | 129 | heredoc 写文件 ~40；`python3 - <<EOF` 等喂解释器 ~80（按规格仍算不透明）；`case`/`$((…))`/子 shell 等少量 |
| 无规则命中 + 触及 Railse 配置（多为未分配会话） | ~130 | 命令替换在 `cd` 之后一律按“目录算不清”；`S=…; cd $S`；heredoc 正文被当命令扫 |
| 超出上限 outward/destructive（开发） | 27 | `curl -X POST`（应当问）；下载到临时目录被算成项目外 → outward；`rm -rf $S/…`（应当问）；`diskutil apfs listSnapshots` 被定成 destructive |

另外发现现有 forbid 的三个绕过（都在有角色时才相关）：`bash <<< 'fly deploy'`、`echo 'fly deploy' | bash`、`$(echo fly) deploy` / `S=fly; $S deploy` 都既不命中 forbid、也不算不透明。

## 文件结构

- Create `internal/policy/rewrite.go`：`rewriteHeredocs`、`trackVars`、`prepareShell`（纯文本改写）。
- Create `internal/policy/rewrite_test.go`：改写本身的正反向单测。
- Modify `internal/policy/shellsplit.go`：`segment.hereStrings` 记下 here-string 的内容。
- Modify `internal/policy/walker.go`：`shellViews` 里补不透明判定（喂解释器、命令名展开、管道进解释器）、命令替换按所在段的目录、管道与后台里的 `cd` 按算不清。
- Modify `internal/policy/forbid_shell.go`：配置目录检查看喂给解释器的 here-string 字面。
- Modify `internal/policy/engine.go`：入口改写；forbid 与改环境变量检查对原文与改写后两份都看。
- Modify `internal/policy/roles.go`、`payload.go`、`paths.go`、`classify_shell.go`：`temp` 字段、`Context.ScratchDirs`、`inProject`。
- Modify `internal/policy/commands.go`：`diskutil` 只读子命令。
- Modify `internal/agent/server.go`（或新文件 `scratch.go`）：按会话算 `ScratchDirs`。
- Create `internal/agent/friction_replay_test.go`：回放工具（环境变量给样本，否则跳过）。
- Docs：`docs/agent-local-loop.md`、`README.md`、`README.en.md`、`cmd/railse/role.go` 模板注释、`docs/hub.md` 如有提及。

---

### Task 1: 回放工具与基线

**Files:** Create `internal/agent/friction_replay_test.go`

- [ ] 写 `TestFrictionReplay`：`RAILSE_FRICTION_CORPUS`、`RAILSE_FRICTION_ROLES` 任一为空或文件不存在就 `t.Skip`；逐行构造 `policy.Context`（`ResolveProjectRoot`、家目录、`~/.railse` 只拼路径），按样本里的角色名绑角色，`Engine.Evaluate` 后按 `handlePermission` 的分支归类（allow / deny / human / passthrough），用样本里 `decided_by=trust:<id>` 的行推断当时生效的限时放行窗口；按理由聚合打印，`RAILSE_FRICTION_OUT` 给了就逐行写结论。
- [ ] 在 main 上跑出基线，数字记进本计划与最终汇报。
- [ ] Commit：`test: 误报回放工具（外部样本，没给就跳过）`

### Task 2: heredoc 改写成 here-string（数据）与喂解释器仍不透明

**Files:** Create `internal/policy/rewrite.go`、`rewrite_test.go`；Modify `shellsplit.go`、`walker.go`、`forbid_shell.go`、`engine.go`、`classify_shell.go`

**Interfaces:**
- Produces: `func rewriteHeredocs(cmd string) (string, bool)`；`func prepareShell(cmd, home string) string`；`segment.hereStrings []string`；`func feedsData(ls []layer) bool`。

规则：
1. `rewriteHeredocs` 用带引号上下文栈（顶层 / `$(…)` / 双引号 / 单引号 / `$'…'`）的词法器找出引号外的 `<<`、`<<-`（不是 `<<<`），读定界符（任何一部分带引号或反斜杠即“带引号”），在下一个同层的换行处吃掉正文直到定界符行；把 `<<WORD` 换成 here-string：带引号的换成 `<<< '正文'`（单引号转义成 `'\''`），不带引号的换成 `<<< "正文"`，正文里 `$(…)`、反引号原样保留、其余的 `"` 与 `\"` 按双引号规则转义（逐字节等价：heredoc 里反斜杠只转义 `$ \` \ 换行`，双引号里多一个 `"`）。没闭合、定界符为空、在反引号里、跨层换行的，返回原文与 false（退回 v0.3.0：整条不透明）。
2. `resolveTokens` 把 `<<<` 后的词记进 `seg.hereStrings`。
3. `shellViews` 里：一段带 here-string 而最内层命令不是“只当数据读标准输入”的命令（`dataConsumers`：cat、tee、head、tail、wc、sort、uniq、tr、cut、paste、grep、jq、base64、shasum、diff、git、gh、read 等；任何一层是 xargs 都不算）→ opaque；管道后面从标准输入读脚本的（`readsScriptFromStdin`）→ opaque。
4. 配置目录检查：喂给非数据命令的 here-string、或整条命令里有管道进解释器时，here-string 的字面提到 `.railse` 或受保护目录就算触及。
5. 有角色时 `hasSQLDrop` 不看喂给数据命令的 here-string 内容（文档里写 drop table 不是删库）。

测试（`rewrite_test.go`、`roles_engine_test.go`）：
- 正向：`cat > notes.md <<'EOF'` / `cat >> f <<"EOF"` / `cat <<\EOF > f` / `git commit -F - <<'EOF'` / `git commit -m "$(cat <<'EOF' … EOF)"` / 正文含 `'`、`(`、`$(fly x)`（带引号定界符）在带 `forbid: fly` 的角色下不越界、项目内写入按 write_in_project 自动放行。
- 反向：`bash <<'EOF'\nfly deploy\nEOF`、`python3 - <<'EOF'`、`sh <<< 'x'`、`cat <<'EOF' | bash`、不带引号的 heredoc 里藏 `$(fly deploy)`（→ forbid 拒）、反引号版、没闭合的 heredoc → 仍越界或被拒；`xargs rm <<< x` 不透明。

- [ ] 写失败测试 → 跑 → 实现 → 跑 → `go test ./internal/policy -race` → Commit `policy: 有角色时 heredoc 正文按数据处理，喂给解释器仍算不透明`

### Task 3: 同一条命令里的字面量变量跟踪

**Files:** Modify `internal/policy/rewrite.go`、`rewrite_test.go`、`roles_engine_test.go`

**Interfaces:** Produces `func trackVars(cmd, home string) string`（`prepareShell` 先 heredoc 后变量）。

规则（拿不准就不替换）：
- 整条命令出现以下任何一项就不跟踪：反引号、引号外的裸括号、`((`、`${…=…}` 类、`{NAME}>` 具名描述符、`IFS` 赋值，或命令词 eval / source / `.` / trap / read / mapfile / readarray / getopts / select / coproc / declare / typeset / local / let / readonly / alias / function / unset / wait、带 `-v` 的 printf。
- 只认“顶层、不在 if/for/while/case/`{` 里、整段只有赋值”的段；它所在的与或链只由 `&&` 连接且不以 `&` 结尾；值是安全字符（字母数字含中文、`_ . / @ % + : , -`），可以整体单或双引号，可以引用前面已跟踪的变量，开头可以是 `~`、`$HOME`、`${HOME}`（家目录已知且命令里没给 HOME 赋值）；不跟踪 `RAILSE_*`、HOME 等受保护的名字。
- 同一个名字在别处以任何赋值形式出现（前缀赋值 `S=x cmd`、`export S=`、`then S=`、子 shell、命令替换里）一律整条不替换；`&&` 链里非首位的赋值，链结束后不再替换。
- 使用处 `$S`、`${S}`（不在单引号、`$'…'`、反斜杠转义里；`$S` 后面不是 `[ : ( {`、前面不是 `~`）按值替换；命令替换内部照样。

测试：
- 正向：`S=/abs/x; cd $S; ls` 不再触及配置也不丢 cwd；`P=~/proj; cd "$P" && make`；`S=/a; grep foo "$S/b.txt"`；`D=build && rm -rf $D` 与 `rm -rf build` 同结论。
- 反向：`S=$(cat x); cd $S; cat roles.yaml`（cwd 仍算不清 → 触及配置）；`S=~/.railse; cp a $S/roles.yaml` → 触及配置；`HOME=/tmp/x claude`、`HOME=/tmp/x; claude` 有角色时越界；`S=/a cmd; cd $S` 不替换；`false || S=/a; cd $S`、`a && S=/a; cd $S`、`if x; then S=/a; fi; cd $S`、`S=/a | cat; cd $S`、`(S=/a); cd $S`、`S=/a; read S; cd $S`、`S=fly; $S deploy`（替换后 forbid 拒）。

- [ ] 失败测试 → 实现 → 通过 → Commit `policy: 同一条命令里字面量赋值的变量按值解析（有角色时，及配置目录检查）`

### Task 4: 遍历器的几处精度与缺口

**Files:** Modify `internal/policy/walker.go`、`roles_engine_test.go`、`wrapper_matrix_test.go`（只加用例）

- 命令替换的内部按它所在那一段开始时的目录走（按占位词计数对齐，对不上退回旧口径），不再因外层任何一处 `cd` 一律算不清。
- 管道里或后台的 `cd` 之后按算不清（现状按跟随，`cd /x | cat roles.yaml` 会算错地方）。
- 任何一层的命令名含展开、通配或命令替换占位词 → 不透明（`$X deploy`、`$(echo fly) deploy`）。

测试：`cd sub && X=go$(sed -n 1p go.mod) go version` 不触及配置；`cd ~/.railse | cat roles.yaml` 触及；`$(echo fly) deploy`、`$X deploy` 在有命令类 forbid 的角色下越界。

- [ ] 失败测试 → 实现 → 通过 → Commit

### Task 5: 有角色的会话的会话临时目录

**Files:** Modify `internal/policy/roles.go`（`Temp *bool` 字段、`tempOn`、`CombineRoles` 取严）、`payload.go`（`ScratchDirs []string`、`inProject`）、`paths.go`、`classify_shell.go`；Create `internal/agent/scratch.go` + 测试；Modify `internal/agent/server.go`（`evaluate` 里带上）；`cmd/railse/role.go` 模板注释。

方案（取舍见汇报）：不放开整个系统临时目录，只认 CLI 自己的会话目录：Claude Code 的 `<临时目录>/claude-<uid>/<项目标识>/<会话 id>/`（临时目录取 `/tmp`、`/private/tmp`、`os.TempDir()` 及其解析后写法）。守护进程只在会话 id 只含字母数字与 `-`、`claude-<uid>` 存在且归本用户、权限 0700 时给出模式；`policy` 里有角色且角色 `temp` 没关时，路径落在这些目录下按项目内；敏感路径、`.railse`、守护进程目录先判，照旧 destructive。没有角色的会话不变；Codex、Gemini 没有这样的目录，不变。

测试：policy：有角色写 scratch → write_in_project，`temp: false` → write_outside，合并角色任一 false 即 false，scratch 下的 `.railse` 仍 destructive，没有角色不变；agent：会话 id 带 `*`、`/` 不给模式，目录权限不对不给模式。

- [ ] 失败测试 → 实现 → 通过 → Commit

### Task 6: 定级偏高逐类处理

**Files:** Modify `internal/policy/commands.go`、`classify_test.go`

- `diskutil list|info|activity`、`diskutil apfs list*` → read（只读查询）；其余照旧 destructive。
- 不改（汇报里列出理由）：`curl -X POST`（outward，开发角色下越界问一次）、`rm -rf` 临时目录（destructive，符号链接两步可删家目录）、敏感路径的 `ls`/`git check-ignore`、本地 `rsync`（`--delete` 会删，另起）、`git stash drop`（确实丢数据）。`git stash apply` 本来就是 write_in_project，函数定义本身是 unknown。

- [ ] 失败测试 → 实现 → 通过 → 确认 `TestNoRolesMatchesMain` 与 agent 的差分测试不变（若变，单列）→ Commit

### Task 7: 文档、回放改后数字、全量验证

- [ ] `docs/agent-local-loop.md` 角色各节与“不防什么”；README 中英“现状与限制”；`railse role init` 模板加 `temp`。
- [ ] 回放改后数字，逐项贡献（按 Task 2～6 依次开启各跑一次）。
- [ ] `go build ./...`、`go test ./... -race`、`go test -race -cpu 2 -count=2 ./internal/policy/ ./internal/agent/ ./cmd/railse/`、`make lint`、`cd web && npm run check`。
- [ ] Commit `docs: v0.3.1 …`

---

## 执行结果（2026-11-13）

回放（`TestFrictionReplay`，原始角色配置，按样本推断限时放行；PreToolUse 2911 条）：

| 阶段 | 需要人点 | 本步消掉 |
|---|---|---|
| 基线（v0.3.0） | 292 | — |
| heredoc 按数据（Task 2） | 259 | 33 |
| 字面量变量跟踪（Task 3） | 210 | 49 |
| 命令替换按段的目录、管道/后台 cd、命令名展开（Task 4） | 187 | 23 |
| 会话临时目录、赋值段按 read（Task 5） | 183 | 4 |
| diskutil 只读查询（Task 6） | 182 | 1 |
| 子 shell 分组单独看（计划外，回放里发现） | 174 | 8 |

把开发角色的上限假设成 `write_in_project`（写作那一档）再回放：795 → 662，其中越界到 `write_outside` 的从多数降到 9 条。

与计划的出入：
- 计划外加了“子 shell 分组单独看”（`(cd sub && make)`）与“只有赋值的一段在有角色时按 read”：前者是剩余配置目录误报的主因，后者不加会让 `S=…; …` 在写作角色下一律越界。
- 喂给解释器的 heredoc 原计划连配置目录检查也看字面；回放显示在 Railse 自己仓库里改文档的 Python 脚本会多拦 42 条，改为只对喂给 shell 的看字面，其余列入“不防什么”。
- 命令替换占位词改成变量展开：修了 0.3.0 里 `cd "$(…)"` 之后把占位词当字面目录的漏判（配置目录检查，有没有角色都适用）。
