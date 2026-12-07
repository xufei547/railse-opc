# 评论区预备问答（英文，每条 ≤ 80 词）

**Is it safe to let a web page approve tool calls?** The hub can only say approve or deny, or hand back the text of an option you picked. It never sends commands. The daemon only makes outbound connections to the hub; nothing listens on your machine. Destructive and outward actions always need a human tap; rules can't auto-allow them.

**Why not Claude Code's Remote Control?** One CLI vs three, a relay through Anthropic's servers vs your own hub, and no risk-based rules layer. If you only run Claude Code and don't mind the relay, Remote Control is fine.

**Doesn't Codex already do this?** Codex has phone approvals through the ChatGPT desktop and mobile apps. The standalone Codex CLI doesn't, and nothing spans CLIs. Railse hooks all three at the CLI level with one set of rules.

**Windows?** Not yet. The daemon talks to the hooks over a Unix socket. WSL works.

**Can I answer Codex or Gemini questions from the phone?** No. Their hook APIs can't inject an answer. You get a notification telling you which terminal to go to.

**Where does my data live?** In a SQLite file on your hub. Payloads are redacted on your machine before they leave it: env values, tokens, home paths.

**Do I need Tailscale?** No. `--local-hub` uses Tailscale Funnel because it's the fastest zero-config way to get HTTPS on a laptop. Any reverse proxy, or the hub's built-in ACME on a VPS, works.

**License?** Apache 2.0, with a NOTICE that keeps the name and logo.

**How is this different from `--dangerously-skip-permissions`?** YOLO mode allows everything. Railse allows the boring 80% and makes you tap for the rest, and it's the same tap whether you're at the desk or not.

**Too noisy? Can I just let one window run for a while?** Yes, with a time-limited trust. Tick "Trust this for a while" on the phone, run `railse trust 2h` in a project, or start with `RAILSE_TRUST=2h claude`. Inside the scope, undecided calls run without asking, with an audit log. Two things stay gated: calls above the role's ceiling, and anything touching Railse's own config. It expires on its own, 24 hours at most.

**I tried 0.3.0 and it asked about everything.** Fair, and it hit me too: I turned it off on my own machine. 0.3.0 treated heredocs and same-line variables as "can't inspect", so ordinary commands tripped the role boundary. 0.3.1 fixes those cases. Replaying two days of my own sessions, prompts that needed a human dropped by about 40%, before a further change for heredocs fed to Python or Node.

**Teams?** Several machines per hub work today, but it's built around one person. Roles are for agents, not for people: there is one human and every agent answers to them.

**Uninstall?** `railse setup autostart --uninstall` stops the daemon (and `--hub --uninstall` the local hub), then remove the `railse hook …` entries from each CLI's settings and delete the binary and `~/.railse`. There's no hook-removal command yet; it's on the list.

**Is this a sandbox? Can't the agent just get around it?** It is not a sandbox, and a determined agent can get around it. It reads shell commands statically and only sees calls that go through the CLI's hooks. It stops mistakes and obvious overreach. The docs list the known ways around it. For hard isolation, use a container and put this on top.

**Then why not just use a container?** A container limits what the process can touch. It doesn't know that `git push` to your real remote is different from `git status`, and it can't ask you. Railse works at the level of "what is this call trying to do", and it reaches your phone. They cover different failures and work together.

**Isn't parsing shell commands a losing game?** Against an adversary, yes, and the docs say so. Against an agent that is simply wrong, it does well: most bad calls are plain `git push --force` or `rm -rf`, not obfuscated ones. Anything it can't parse is rated unknown, and the built-in rules never auto-allow unknown.

**What stops the agent from editing its own role file?** Calls recognized as touching Railse's own config directory never get auto-approved: not by rules, not by a time-limited trust. A human has to approve. A path built from a variable or reached through a symlink can slip past that check; it's on the documented list.

**How do nested agents work?** The hook connects over a Unix socket. The daemon reads the peer's process ID from the socket and walks up the process tree itself. If an ancestor is another agent session with a role, the child gets the stricter of the two. A process that detaches from the tree won't inherit.

**Did an AI write this?** Mostly. I decided what to build and I run it on my own machines every day. For the security-relevant part I had a second, different model try to break it over several rounds, read-only. Each round found something real. The fixes and the remaining gaps are both in the repo.

**Does the role apply to Codex and Gemini?** Partly. Gemini's hook can only deny, so out-of-bounds calls are refused instead of asked. Codex is hooked at its permission prompt only, so roles don't apply in its no-approval mode or `codex exec`.
