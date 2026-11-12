# Show HN：标题、正文、作者首评（v0.3 版）

发帖人：作者本人的 HN 账号 `xufei547`。时间：v0.3.1 发布并在作者机器上跑满三天之后，选周二到周四的北京时间 20:00–22:00（见 `runbook.md`）。发完 2 分钟内发作者首评。

这一版的故事从“手机审批收件箱”换成“给每个 agent 一个角色（权限边界）”。口径只有一条，全文不许越过它：**角色约束的是正常接入钩子、Railse 认得出的工具调用，挡误操作与明显越权；它不是沙箱，不保证挡住被注入后刻意规避的 agent。** HN 上被人指出来不如自己先说。

## 标题（≤ 80 个字符，按字符数不是字节数；发帖前三选一，推荐第一条）

```text
Show HN: Railse – give each coding agent a role, approve the rest by phone
Show HN: Railse – roles and phone approvals for Claude Code, Codex, Gemini CLI
Show HN: Railse – permission roles for coding agents, self-hosted, not a sandbox
```

## 正文（Show HN 正文只放链接与几句）

```text
Railse is a self-hosted policy layer for people running Claude Code, Codex CLI and Gemini CLI. Each agent session gets a role: the directories it belongs to, a risk ceiling, and a deny list. Tool calls inside the role run on their own. Anything above the ceiling goes to your phone, and can't be "remembered" or time-trusted away.

It is not a sandbox. It stops mistakes and obvious overreach on tool calls that go through the CLIs' hooks, and the docs list what it does not stop.

One Go binary plus a PWA. Your laptop can be the hub.

Repo: https://github.com/xufei547/railse-opc
```

## 作者首评

```text
Author here. I run several coding agents at once for a one-person company. First I built a phone inbox for their "allow this?" prompts. Then I noticed the real problem: every agent had the same permissions. The one fixing typos in docs could push to main just like the one doing releases.

So 0.3 adds roles. A role is a few lines of YAML on your machine:

  - name: writer
    dirs: ["~/dev/*/docs"]
    ceiling: write_in_project
    forbid: [{command_prefix: "git push"}]

A session gets its role from the directory it runs in, or from RAILSE_ROLE=writer when you start it. Calls above the ceiling always need a human, and that can't be remembered or covered by a time-limited trust. Deny-list hits are refused outright. A nested agent started by another agent inherits the stricter of the two roles. The daemon works that out from the process tree, not from what the hook claims. The phone has a page that shows each role: what is waiting, what was blocked, what ran on its own.

What it is not: a sandbox. It sees tool calls that go through the CLIs' hooks, and it reads shell commands statically. It will not see inside a script the agent writes and then runs. It will not resolve a command name built from a variable, or follow a process that detaches from the tree. The docs have a section called "what roles do and don't stop" with the list. If you need hard isolation, run the agent in a container and use this on top.

How I tested that claim: the code was written with Claude, and I had a different vendor's model review it adversarially, read-only, for several rounds. Every round found a real bypass (wrapper commands, env tricks, a forged session-end event). I fixed what had a principled fix and wrote down the rest. I'd rather you find the next one here than in production.

Other honest limits: Codex is only hooked at its permission prompt, so roles don't apply in its no-approval mode or in `codex exec`. Gemini's hook can only deny, so out-of-bounds calls there are refused, not asked. macOS and Linux only. On iPhone the PWA must be on the Home Screen for push.

Everything from before is still there: seven risk levels, rules that auto-allow the boring calls, approvals and Claude Code's multiple-choice questions on your phone, your own hub.

Apache 2.0. Happy to go into the hook mechanics, the shell analysis, or why I think a policy layer is still worth having next to a sandbox.
```

校对清单：每个事实对照 `facts.md`（v0.3 的行在表的后半）；没有一句超过 25 个词；不出现感叹号；全文不出现 “secure”“guarantee”“prevents” 这类承诺词，用 “stops … on …”“needs a human”“refused” 这类只说机制的词；不提定价与收费计划。
