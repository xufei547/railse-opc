# 发布素材事实核对

发布前一天再核对一遍"核对日期"早于发帖日前 7 天的行；v0.3 的行在表的后半。表里"结论"是成立 / 改写 / 删除；"改写"的行写出允许使用的说法。

| 论断 | 出处 | 核对日期 | 结论 |
|---|---|---|---|
| Claude Code 的 Remote Control 只覆盖 Claude Code 一个 CLI | https://code.claude.com/docs/en/remote-control ："Remote Control is a Claude Code feature." 全文未提 Codex、Gemini | 2026-11-01 | 成立 |
| Remote Control 经 Anthropic 的服务器中转，会话记录存在 Anthropic | 同上："the server routes messages between the web or mobile client and your local session"；"the session transcript … is stored on Anthropic servers"；"Execution and filesystem access stay on your machine" | 2026-11-01 | 成立。说法：relays through Anthropic's servers; the transcript is stored there; execution stays local |
| Remote Control 需要 Anthropic 账号与订阅，API key 不行 | 同上："available on Pro, Max, Ultra, Team, and Enterprise plans. API keys are not supported." | 2026-11-01 | 成立 |
| Remote Control 要求电脑开着、claude 进程一直跑 | 同上："your computer has to stay on and the `claude` process has to keep running." | 2026-11-01 | 成立（Railse 同样要求守护进程在跑，表里别拿这条当差异） |
| Remote Control 能在手机上批准权限、答问题 | 同上：推送设置 "Push when actions required" 覆盖 "permission prompts and questions" | 2026-11-01 | 成立。表里 Questions on the phone 两边都写 Yes |
| Remote Control 没有按风险自动放行的规则层 | 同上：全文未提；最接近的是 `--permission-mode <mode>`。Claude Code 自身有 settings 里的 allow/deny 列表 | 2026-11-01 | 改写：不能说"没有规则"。说法：Rules — Claude Code's own allow/deny lists; nothing risk-based, nothing you can teach from the phone, nothing shared across CLIs |
| Codex CLI 没有官方的手机审批通道 | https://learn.chatgpt.com/codex/mobile ："Review commands and requested actions before Codex continues working on your connected computer"，按钮 Approve / Always approve / Deny；配对经 ChatGPT desktop app（Mac 或 Windows）扫码 | 2026-11-01 | 改写：Codex 有官方手机审批，但走 ChatGPT 桌面应用加 ChatGPT 手机应用；单独的 Codex CLI 没有。说法：Codex's own phone approvals go through the ChatGPT desktop and mobile apps; the standalone CLI has none |
| Gemini CLI 没有官方的手机审批通道 | 搜索只见第三方（Pushary、Happier），Google 文档未见 | 2026-11-01 | 改写：说 "nothing official that I know of"，不说 "none" |
| Claude Code 的 PreToolUse 钩子可以用 updatedInput.answers 代答 AskUserQuestion | v0.1.5 真机验证（Claude Code 2.1.280），记录在 `docs/superpowers/plans/2026-10-31-railse-opc-v0.1.5-answer-questions.md` | 2026-11-01 | 成立 |
| iOS 的 Web Push 要求网页加到主屏幕 | https://webkit.org/blog/13878/web-push-for-web-apps-on-ios-and-ipados/ ：iOS/iPadOS 16.4 起 Home Screen web apps 支持 Web Push | 2026-11-01 | 成立 |
| Railse 的 hub 对审批只能回答批准或拒绝，对提问只能给选项文字或一句话 | 代码：`internal/hub/api.go` 的 decide 与 answer 接口；`internal/agent` 的 `handleAsk` 只把答案填进 `updatedInput.answers` | 2026-11-01 | 成立 |
| Railse 守护进程只向外连 hub，本机不监听端口 | 代码：`internal/agent/hubclient.go`（WebSocket 外连）；本机只有 Unix socket `~/.railse/agent.sock` | 2026-11-01 | 成立 |
| 规则永远不能自动放行 outward / destructive | 代码：`internal/policy` 的内建规则与"记住"的限制；README "它怎么做" 第 6 条 | 2026-11-01 | 成立 |
| 角色由目录或 `RAILSE_ROLE` 绑定；越过 `ceiling` 必须人来定，不能“记住”、不能限时放行；`forbid` 命中直接拒 | 代码：`internal/policy/roles.go`、`engine.go` 的 `Evaluate`；`internal/agent/server.go` 的 `handlePermission`；hub `internal/hub/requests.go` 对 `beyond_role` 回 400。文档：`docs/agent-local-loop.md`“判定顺序” | 2026-11-13 | 成立 |
| 嵌套会话继承上层会话的角色（取更严），依据是守护进程自己从连接对端重建的进程祖先链，不信钩子自报 | 代码：`internal/agent/peercred.go`（macOS `LOCAL_PEERPID`、Linux `SO_PEERCRED`）、`procinfo_*.go`。文档：`docs/agent-local-loop.md`“嵌套会话” | 2026-11-13 | 成立。只说 “from the process tree, not from what the hook claims”；不说 “cannot be bypassed”（脱离进程树的继承不到） |
| 手机上有按角色的总台页：等我、放行中、24 小时内拦下与自动放行、最近动作 | 代码：`internal/hub/desk.go`、`web/src/pages/Desk.tsx`；`GET /api/desk` | 2026-11-13 | 成立 |
| 角色不是沙箱：看不见脚本里的内容、变量拼出来的命令名、脱离进程树的进程 | 文档：`docs/agent-local-loop.md`“角色防什么、不防什么”（机器侧实现者自列的清单） | 2026-11-13 | 成立。这是全文口径，任何素材不得写得比它强 |
| 触及 Railse 自己配置目录的请求不接受任何自动放行 | 代码：`internal/policy/engine.go` 的 `ControlPlane`、`forbid_shell.go` 的 `touchesControlPlane` | 2026-11-13 | 改写：只说 “recognized as touching Railse's own config”；变量拼出的路径、经符号链接的写入识别不出 |
| 代码由 Claude 写，另一家厂商的模型做了多轮只读对抗审查，每轮都找到真实的绕过 | 本仓库会话记录：Codex（`gpt-5.6-sol` 两轮、`gpt-6.1-sol` 三轮加一次窄复核），发现见 v0.3 规格第 10 节与各修复提交 | 2026-11-13 | 成立。说 “a different vendor's model” 与 “several rounds”，不点名型号、不报具体轮数 |
| Codex 只接了 `PermissionRequest`，免确认模式与 `codex exec` 下角色管不到 | 文档：README“现状与限制”、`docs/agent-local-loop.md`“三家 CLI 的差异” | 2026-11-13 | 成立 |
| Gemini 的钩子只能拒绝，越界与触及配置的调用一律拒绝 | 代码：`internal/agent/hubdecider.go`、`internal/adapter/gemini.go`；文档同上 | 2026-11-13 | 成立 |
| v0.3.0 刚发布时误报确认很多（作者机器 40 小时约 360 次要人点，约 230 次是同一条规则） | 作者机器审计的统计（不入库）；v0.3.1 的回放数字见该版本的计划文档 | 2026-11-13 | 发帖时只在被问到“会不会很吵”时提，并给出 v0.3.1 改后的数字；数字以 v0.3.1 汇报为准，发帖前回填 |

## 对比表允许的说法（README.en 与 Show HN 首评共用）

| | Claude Code Remote Control | Railse |
|---|---|---|
| CLIs covered | Claude Code | Claude Code, Codex CLI, Gemini CLI |
| Where it runs | Relays through Anthropic's servers; the transcript is stored there; execution stays local | Your own hub (laptop with Tailscale Funnel, a VPS, or Fly); nothing leaves your machines except what you choose to self-host |
| Rules | Claude Code's own allow/deny lists; nothing risk-based, nothing taught from the phone | Seven risk levels; low-risk calls auto-allowed; "remember" from the phone; destructive and outward actions never auto-allowed |
| Per-agent boundaries | None; one permission setup per Claude Code install | Roles: directories, a risk ceiling and a deny list per agent session; nested agents inherit the stricter role. Not a sandbox |
| Questions on the phone | Yes | Yes (Claude Code's `AskUserQuestion`; Codex and Gemini questions are shown, not answered) |
| Account needed | Pro, Max, Ultra, Team or Enterprise plan; API keys not supported | None beyond your own hub password |
