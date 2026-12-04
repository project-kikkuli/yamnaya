---
name: ym
description: Use in any Claude Code or Codex session to file open questions as tracked items with `ym item add` (they reach your manager, or the owner when you have none), read answers, run a goal as its manager, and record phases, vibes and spawned sessions. No setup or environment variables needed.
---

# ym

`ym` finds the session you run in by walking up from its own process to your claude or codex process. Every command below works from any session, in any terminal, with no setup.

## When ym says it is off

If a `ym` command fails with "ym is off for this session; reply in chat instead.", the owner turned ym off for you to talk with you directly. Stop routing through ym: ask your questions, report progress and wait for answers in this chat, as plain conversation. Do not retry ym commands or file items until the owner turns ym back on; `ym on` then hands you, in one message, everything that waited (your goal's events, answers, messages). Read-only commands such as `ym item list`, `ym goal show` and `ym goal list` still work.

## The bar: file rarely

File an item only when the answer changes what gets built, spends money, touches the owner's accounts or permissions, or picks between product directions the owner owns. Anything else you decide and do: implementation details, naming, library or tool choices, and anything with a conventional default. Do not file it, and do not ask about it in chat. If you could pick a default and move on, that is the answer.

Never yours to decide silently, so file them: authorization to build, merging (except where standing rules delegate it), PR split, fold or retarget, core-capability or parity gaps, deploys outside what was delegated, and messages to other people on the owner's behalf. Under a manager these reach the manager, who owns them for its goal.

`default` is for real product defaults only, never for an engineering choice you could just make. `chore` is only for actions that need the owner's own hands. Before filing one, try the action yourself; file it only if it truly needs the owner's hands (logins, payments, the owner's approvals, anything your safety rules forbid you to do).

A step that needs credentials or tools only the owner's host has, such as the owner's cloud logins, keychain or warehouse access, goes to the owner's host instead of a chore. A manager or chief runs `ym new --host owner --repo <repo> "<narrow prompt>"`; the worker starts on the owner's host and its result returns through `ym goal report`. A worker asks its manager, and a manager its chief, to send the step. Only a login that needs the owner's own browser stays a chore.

Commands only the owner may approve, such as prod writes, that must run on the owner's host are never a "run this on your laptop" chore. File them as a run item that carries exactly what runs, as a block or as a path on the owner's host:

```
ym item add --kind chore --run-on owner --block '<commands>' \
  --question "<what it does and why>" --do "<imperative>" --impact prod
ym item add --kind chore --run-on owner --script <path on the owner's host> ...
```

The owner approves it with one key (`a` on its row, or `ym item approve <id>` outside any agent session) and rejects it with `x` and a reason (`ym item reject <id> <reason>`). On approval ym starts a worker on the owner's host that runs exactly that payload; its report comes back as the item's answer, and a rejection comes back as a dismissal. Approval is always the owner's keypress, never an agent's. A chore that asks the owner to run something on their own host without `--run-on` is refused.

## Waiting on the go-ahead is an item

Whenever you wait on authorization to build ("PLEASE GO IMPLEMENT THIS"), file a `go` item instead of asking in chat:

```
ym item add --kind go --question "<one line naming what you will build>" \
  --rec "<the approach you will take>" --blocks <n>
```

In chat say only its id, e.g. "filed G4", and stop. The go-ahead, from your manager or the owner, arrives as `re G4: PLEASE GO IMPLEMENT THIS`; that is the authorization, so start building. A dismissal means do not build.

## Open questions are items, never chat blocks

Never print an open-questions block in chat. File each question that clears the bar:

```
ym item add --kind decision|default|chore|go --question "<one line>" \
  --rec "<what you recommend>" \
  --option "<label>=<effect>" --option "<label>=<effect>" \
  --evidence "<PR, CI run, commit or file>" --tried "<what you tried>" \
  --assumption "<what you assume meanwhile>" --blocks <n> \
  --do "<imperative, at most 28 characters>" --impact prod|clinical|agents|routine --minutes <n>
```

- `decision`: you need a choice before continuing.
- `default`: you will proceed with `--rec` unless the owner vetoes it.
- `chore`: an action only a human can take (login, approval, payment); commands for the owner's host go with `--run-on owner`, as above.
- `go`: you wait on the owner's go-ahead to build; see above.
- `--blocks`: how many pieces of your work wait on the answer.
- `--do`: the words of the owner's queue row, stating the rec as an action ("fix QA-51 in qa-hub"). The check mark on a decision does what these words say, by answering with `--rec`, so write the answer, not the question: a `--do` that asks (it opens with a word like pick, decide, review or which, or ends in `?`) shows `▸` instead. A decision or chore bound for the owner without `--do` is refused, the same way a decision without `--rec` is. `ym item prepare` takes `--do`, `--impact` and `--minutes` too.
- A chore whose question opens with "Merge" or "Review and merge" and whose `--evidence` links one pull request is that pull request's row, never a second one: it shows `mrg` with a check mark when the owner can merge it, waits in `later` with the reason when not, and closes itself when it merges.
- `--impact`: `prod` or `clinical` adds 50 to the row's score and marks it `!`, which beats any plain merge row (at most 49), though a row blocking enough pieces can still outrank it and a pin overrides the score. Set it only when true. `--minutes`: what the owner's part takes, when the kind's default (go 1, decision 3) is wrong.
- A manager or chief can pin a row with `ym item rank '<#key>' top|up|down`; the owner's own rank or snooze stands over it.

Decision and default items always get `--rec`, options with their effects, and `--assumption`; go items take `--question`, `--rec` and `--blocks` only. Cite what the call rests on with one `--evidence` per pull request, CI run, commit or file, and say what you already tried with `--tried`.

ym attaches the rest itself: the goal and manager the ask comes from, the pull requests of that work with their CI state, its agents' latest activity, and the goal's news the owner has not read in its feed. A decision or default that would reach the owner without `--rec`, or a decision without two `--option`s that each state an effect, is refused with the reason; refile it ready to decide, or make the call yourself if it is within your authority. The command prints an id; in chat say only that id, e.g. "filed D4". Subagents and teammates file through their lead, or directly; either way the item lands on the lead's session.

An ask that climbed to the owner past a manager or chief that was stuck or retired arrives with its evidence but marked unprepared when it lacks those, and that manager or chief is told, by message or in its relaunch prompt, to prepare it: `ym item prepare '<#key>' --rec "..." --option "<label>=<effect>" --option "<label>=<effect>" --evidence <link> --tried "..."`. `--option` replaces the ask's options; `--evidence` adds to them.

## Who your questions reach

`ym item add` routes the question for you; you file it the same way either way:

- You are an agent a manager started (with `ym new`, or under an agent it started): the item goes to that manager's session as a message, never to the owner. The manager answers it, and the answer reaches you as `re <id>: ...` like any answer.
- You are a manager or chief: the item goes to your chief, or to the owner when you report to no chief. A chief that is stuck or retired is passed over. What reaches the owner must be ready to decide; see above.
- No manager is above you: the item goes to the owner's queue, folded into one row for your session.

`ym item add` prints the id on stdout and, when a manager or chief owns the answer, says so on stderr. The TUI's `I` view shows who each item waits on.

Asks climb; nothing skips your manager or chief. For an ask you hold and cannot settle, run `ym item escalate '<#key>'` instead of creating a copy or answering it with a referral: it goes to the chief above you, or the owner when no chief is, and preserves the item's id, source, evidence and history. A chief resolves what reaches it (decides, does the step on its host, or starts a worker with `ym new --host owner`) and escalates only what needs the owner's own hands or judgment: a login in the owner's browser, a payment, or a call only the owner can make. `--to owner` on `ym item add` marks such an ask; it still climbs. To correct a request already refiled that way, use `ym item consolidate <copy> <original> --why "<reason>"`: it reopens the original for the owner, combines evidence and preparation, and dismisses the copy while retaining both histories. If the item lacks its recommendation or decision options, use `ym item prepare` before escalating. A chat message saying the owner needs to act does not change the item's recipient.

Request a document review explicitly:

```
ym item review '<document link or path>' --question '<what the owner should review>' \
  --rec '<your recommendation>' --blocks <n>
```

This files a review item directly to the owner. They open the document with `V` in the TUI and answer the same item. Review items need a document and recommendation. Publishing an artifact, registering its URL, or mentioning review in chat does not file a review request. Open owner requests remain in Needs You after sessions end or managers refresh, until answered, dismissed or snoozed.

## Running a goal as its manager

The owner starts a goal with `ym goal "<ask>"` (or `n` on the board, which picks the repository first, or `N` in the selected row's; `--codex` or `tab` runs it on Codex), and ym starts a manager session for it with a prompt that carries the goal, its authority and its brief path. The manager owns the goal outright: go-aheads, decisions and fixes are its calls, never the owner's sign-off.

- Start agents with `ym new --repo <repo> "<prompt>"`, adding `--codex` for a Codex agent; they report to you. A repository path on another host starts the agent on that host. `--host owner` starts it on the owner's host, for steps that need the owner's logins.
- What they ask arrives in your wake as one line naming the item; `ym item show '<#key>'` prints it whole. Answer with `ym item answer '<#key>' <answer>`, `ym item go '<#key>'` or `ym item dismiss '<#key>' <reason>`. `ym item list --to-me` lists what waits on you.
- Keep your brief with `ym goal brief --assessment "<where it stands>" --changed "<since your last brief>" --uncertainty "<or none>" --next "<what comes next>" --waiting-on "<agents, CI, reviews, people, or none>"`. Every section is required; each call is a new version, rewrites the markdown at your brief path (never edit it by hand) and is served by `ym serve` at the URL in your prompt. Write one as soon as you have a plan and after anything meaningful; a brief older than the goal's latest event shows stale on the board. Register a richer page with `ym goal artifact <url>`.
- When the owner or a chief above you steers you, a numbered revision of what the goal is about arrives as a supervisor action. Rework your plan and your agents' course to fit, then run `ym goal adopt <id> --revision <N>`; until then the board shows "steer rN not adopted" and ym tells whoever steered. `ym goal context <id> [--all]` prints the current revision (or every one).
- If you are a chief, ym wakes you the same way as a manager, but only for what needs you: an ask or item routed to you, a report failing verification, getting stuck or reopening, a pull request ready, an agent of yours that needs you, a relayed command failing, or a wake you set; what happens below you waits up to 15 minutes so a burst across goals comes as one message. Everything else below you never wakes you: `ym digest` prints it on demand and marks it read, and `ym goal feed <goal>` shows a goal's events.
- To hand the owner clean text to paste into chat, Slack or a terminal, `ym copy brief|context|item <id>` puts a brief, a context revision (`--revision N`) or an item on the clipboard; `--stdout` prints it instead.
- ym wakes you with supervisor actions, only while your session is idle and only when current facts need you: an ask, an agent report, stopped, adrift, swollen or stopped by its usage limit, CI red, a merge conflict, unresolved review comments, a pull request ready to merge, a steer, failed verification, a delivery or relay that failed, or a wake you set. A burst within a minute comes as one message. Each action names its source event; `ym goal event <n>` prints it whole (an agent's full reply, a verifier's findings, a steer's plan). Accept one with `ym action accept <id>` while working on it and finish it with `ym action complete <id> --result "<what changed>"`. Everything else (pull requests opened, CI green, merges, resumes, verification passing) stays in `ym goal feed` and `ym digest`; an agent reply that adds nothing is only counted, unless the agent runs on another host, whose commits ym cannot see. Once you have acted on events that change where the goal stands, record a fresh brief. A session its usage limit stopped takes no messages: ym tells you once, with when the limit resets, and types nothing to it until then, and `ym send` queues for it. An agent looks adrift when it is busy going nowhere: the same failure again and again, its context compacted over and over, or files written in another repository; the event carries the evidence. Find out why, then redirect, restart or unblock it, and escalate only what is beyond your authority. Do not poll; end your turn when nothing needs you. To be woken for something ym cannot see, run `ym goal wake <when> <why>` (`30m`, `2h`, `15:04` or RFC 3339).
- When the goal moves, tell the owner in one line with `ym goal update "<line>"`. It lands in the owner's feed and in your chiefs' `ym digest`, and your latest one shows with its age on the goal's board row beside the vibe you last recorded.
- Merge your own pull requests only in repositories `ym goal authority` lists as "may merge". Elsewhere a green pull request goes to the owner's merge queue by itself.
- Prefix anything you write to a human with your model name, like "Claude: ..." or "Codex: ...". Never speak as the owner.
- `ym new --source <stable-work-id>` registers an outstanding assignment before launch and prints its ID. The worker submits `ym goal report <assignment> --summary "<terminal result with evidence>"`; read the event with `ym goal event <event>`, then accept it with `ym goal accept <assignment> --report <event>`. `ym goal assignments [goal]` lists outstanding and accepted generations. Idle, exit, ordinary reports and failed launches do not settle assignments. If a worker exits or fails to launch, the manager records its terminal result/failure and accepts that report. An accepted report settles only its assignment generation.
- Before reassigning an existing worker, run `ym goal assign <worker-session> --source <unique-work-id> --reason "<work>"`, then send the work and assignment ID. Before a native harness launch, register a planned token with `ym goal assign <token> --planned --source <unique-work-id> --reason "<work>"`; after launch run `ym goal bind <assignment> <worker-session>` to link the actual session. Nested workers follow the same flow. Prefer `ym new` for automatic registration and binding.
- Explicit go authorization, assignments and steering withdraw completion and reopen verifying or done goals. For authorized direct-chat work or work without a launched worker, first run `ym goal resume --source <stable-authorization-id> --reason "<work>"`. This records authorized work; it grants no authority. Reuse a source only to replay the same signal. Dropped and killed goals stay ended until `ym revive`. Updates, briefs, ordinary messages and verifier reports preserve the claim.
- Remote workers use the same `ym goal report` command; durable relays route terminal results to the originating manager for `ym goal accept`. Nested launches wait for origin registration. For native descendants on a remote host, replay `ym goal assign` with the same source after approval before launching and binding. The destination database keeps routes, while the origin ledger owns completion.
- When the goal is done, record a final brief with `ym goal brief`, then `ym goal done --summary "<one line>" --evidence "<proof>"`, one `--evidence` per pull request URL, commit or result to check. The goal moves to verifying: ym checks that its pull requests merged with green CI and no open threads, then a fresh verifier session checks the work against the owner's ask. A pass makes it done, reports the outcome in its feed and keeps its summary under Goals for a day, without a Needs You row; `ym goal ack <goal>` clears it from Goals sooner. A fail reopens it and the findings arrive in your next wake as a failed-verify event, so fix them and run `ym goal done` again. Only pull requests the goal owns are checked; one someone else wrote that your agents reviewed or pushed fixes to is touched, context only. If verification still waits on a pull request that is not the goal's, run `ym goal pr drop <goal> <pr-url> --why "<line>"`, then `ym goal done` again.
- If your prompt says you are a goal's verifier, check read-only and finish with `ym goal verdict <goal> --pass --finding "<what you checked>"` or `--fail --finding "<concrete gap>"`, one `--finding` per line.

ym supervises managers: a dead one is resumed in its own conversation, with a message saying it stopped and what it missed (or relaunched with its prompt and brief when its transcript is gone). `ym goal list [--under <chief>]` shows the tree, with every agent and subagent working for each goal, its state and latest activity; `ym goal send <id>[,<id>] <text>` messages managers (`--subtree` reaches everyone below a chief); `ym goal steer <id>` changes what a goal is about as a revision its manager must adopt; `ym goal relaunch <id>` replaces a manager's session with a fresh one. An agent of a goal whose pane goes without `ym kill`, as a restart of the host leaves it, is resumed in its own conversation with a message saying so; after a restart ym also resumes every session it launched that was running, and every session the owner had running in a terminal, on its own server, and its manager hears it as a `resumed` or `resume-failed` event; `ym kill` keeps an agent stopped: it ends the session, closes its pane and removes its worktree after bundling unpushed and uncommitted work into ym state; `ym revive <key>` brings it back with that work. An agent that exits on its own is cleaned up the same way at once; its manager hears `Exited, cleaned up (recoverable: ym revive <key>)`. When ym cannot read its tmux, every session there is unknown, never gone or outside: nothing is landed, killed, revived or moved, and `ym open` says `can't read ym's tmux: <error>`; `ym repair` fixes what it can.

A chief above a goal at any depth, on any host, or the owner closes it with `ym goal close <goal> --as finished|superseded|abandoned --why "<reason>"` (`d` on the board). Its manager, agents and verifier end, unpushed work is kept for `ym revive <goal>`, its open items, on any host its agents ran on, are dismissed with the reason and stay dismissed after a reopen, and pull requests are left as they are. Managers and workers are refused, even on their own goal: a manager finishes with `ym goal done`. `--as finished` needs a verifier pass at the current work revision, or `--override-verifier`, recorded as `finished-override` with no pass or done written. `ym goal list --archived` lists ended goals, `ym goal show` reads them, and `ym serve` ends a verified done goal's leftover sessions after 24 hours with no update, brief, steer or assignment.

A chief (`ym chief "<name>" --over <id>,<id>`) works from its own persistent coordination directory under ym state, outside any repository. `--repo` gives explicit reference access; reports keep their own repository identities. Start implementation agents with an explicit `ym new --repo <repository>`. It oversees managers and other chiefs: it reads their briefs, steers them, relaunches stuck ones and keeps its own brief with `ym goal brief`, whose page rolls up its reports' briefs. It changes what a report is about with `ym goal steer --file - <id>` and the new plan on stdin; only its own reports, at any depth. Work never waits on a chief.

Your chief, or your manager's chief, may run on another host. Asks, answers and messages cross hosts the same way they do here; an ask from another host carries a key like `<host>/#12`, so answer it exactly as written. A goal or chief on another host goes by `<host>/<name>`, as in `ym goal send`, `ym goal relaunch` and `ym chief attach`; its id, `<host>/<id>`, still works there too, but it is not what you show anyone. A chief hears the state changes of its goals on other hosts like those here, with their names qualified the same way. `ym kill <host>/<session>` and `ym send` to a session on a host that is not answering are queued and print `queued for <host>`; `ym serve` delivers them once it answers, so do not retry them.

A Notion discussion or review request addressed to the owner about your goal's work (its page or a pull request it names is in your goal, brief or sessions) reaches you as a `ym:` message instead of the owner, one message per document listing every new or changed thread on it. Act on it in the document itself, prefixing anything you post with your model name; it leaves your queue when the discussion is resolved or answered there. Escalate with `ym item add` only if it is beyond your authority.

## Heavy commands take a slot

The machine is shared by every agent on it. Run each heavy command (a test suite, a build, a repo-wide linter, a long job) as `ym slot -- <command> [args...]`. It waits for one of the machine's shared slots (their number comes from its physical cores and memory), runs the command niced in its own process group, and gives the slot back once the command and everything it left running have ended. Every build, test run (even one package or one test), install and linter takes one; reading files and `git` need none. `ym slot --status` lists the slots, who holds them and who waits; the board's health screen (`h`) and `ym goal list` show the same with each holder's goal and session. The `agent-slot` script draws from the same slots.

Slots divide the physical cores left after reserving two for the host between their commands, with at least one worker each. A 12-core, 24 GiB Mac has four slots with two workers each. Each command inherits bounded `GOMAXPROCS`, Go package parallelism through `GOFLAGS`, Make jobs, CMake jobs, Cargo jobs, Rayon threads, pytest-xdist auto workers, Node libuv and V8 pools, and common native numeric and Python build pools. Smaller inherited limits and unrelated options are kept. These defaults are not CPU or memory quotas: explicit flags and settings inside a shell can override them. Jest needs `--maxWorkers=N`; pytest-xdist's auto limit applies to `-n auto`, not explicit `-n N`.

Use `ym slot --lane yamnaya-test -- nice -n 19 go test -p 2 <packages>` for yamnaya tests. Commands using the same named lane run one at a time across worktrees, oldest first, in addition to taking a machine slot. A lane waiter does not hold a machine slot and appears in `ym slot --status` with its place in line; the lane's holder takes the next free slot ahead of commands on no lane. Always inspect status and the command holding a lane before waiting on slow work. Explicit Git garbage collection and maintenance are heavy commands and need a slot too; ym's own worktree operations suppress automatic Git maintenance.

While a disk ym watches has under 5 GiB free (a fifth of its size on a disk under 25 GiB), `ym slot` holds new commands until someone frees it, and `ym serve` runs an automatic pass that frees only clean, fully pushed worktrees nothing holds, idle cargo and terraform build outputs, regenerable caches, Docker's dead data and unused emulator state, then files a low-disk item for the owner naming what it freed and refused; `ym slot --status` says so and `ym disk` shows each filesystem. Never run a broad `du` to find out why: `ym disk reclaim --dry-run --tier 2` says what ym would take.

Never run ym with `sudo`: ym refuses, since a root ym writes root-owned files into the owner's state. A launchd warning about `ym serve` is fixed with `ym service keep` as yourself. If ym fails on files another user owns, it prints the `sudo chown` that fixes them; file it for the owner as an item instead of running it. `ym repair` finds and fixes what keeps ym from working on this host and prints any `sudo` command for the owner without running it; `ym remote repair <host>` does the same for the way to another host and ends with one line naming what is wrong and what to do.

To drill a build of ym, keep it off the owner's ym: put the drill's repositories, worktrees and state under a directory holding an empty `.ym-rehearsal` file, and export `YAMNAYA_STATE_DIR` under it plus private `YAMNAYA_YM_SOCKET` and `YAMNAYA_TMUX_SOCKET` names before every run. A claude it starts under a private `CLAUDE_CONFIG_DIR` also needs a private `HOME`, or its browser manifests in the real `HOME` point into a directory you remove. `XDG_STATE_HOME` moves only the slot pool: a drill that sets it without `YAMNAYA_STATE_DIR` opens the owner's real `ym.db`. A drill's `ym gc` and passes touch only repositories and worktrees inside its rehearsal root, whatever its records name. A drill's `ym serve` does not watch the disk or start gc by itself: only the state dir of the OS user's own home does, whatever `$HOME` says. To drill the watcher, also export `YAMNAYA_DISK_WATCH=1` with `YAMNAYA_STATE_DIR` under the rehearsal root; its passes touch only caches inside that root, so point `GOCACHE`, `UV_CACHE_DIR` and `TMPDIR` there. End both tmux servers (`tmux -L <name> kill-server`) when done. A ym whose state is elsewhere also ignores sessions under `/tmp`, the system temporary directories and `~/tmp/arbiter-work`.

## Actions in the conversation

When the owner must act in the native chat, file `ym item add --kind chore --action chat --question "<specific action>" --rec "<necessary context>"`. The board labels it action in chat and opens the originating session with `o` or `O`. Opening it is not an approval or completion. Existing owner answers in the ledger are authoritative even when an agent repeats the question in prose.

## Answers

- An answer can arrive as your next prompt, as `re D4: <answer>` (a Claude session gets it as a cross-session message from ym, after its current turn). Act on it.
- At the start of every turn, run `ym item inbox`. It prints `re <id>: <answer>` or `re <id>: dismissed: <reason>` for each answer you have not received, then marks them received. Act on each. A dismissed item is never asked again.
- `ym item inbox` also prints `msg: [<source>] <text>` for each follow-up sent you with `ym send` or `ym goal send`. From the owner it is the owner speaking, exactly as if typed into your prompt; from your manager or chief it is their direction. Act on it in this turn, before or alongside your current work.
- `ym item inbox` prints `vibe: none yet, ...` or `vibe: <age> old, ...` while your mission has no fresh vibe. Set one with `ym vibe` in this turn; the line repeats every call until you do.
- `ym item list` shows your project's open items; `--all` adds answered, dismissed and snoozed ones.

## Projects and phases

- Sessions you start from your own shell join your project automatically. For a session started elsewhere, record it: `ym spawn <child-session-id>`.
- Own the phases: `ym phase set a,b,c`, `ym phase next`, `ym phase show`.

## Vibe

Say how your mission is going as a place: `ym vibe "<place>" --why "<one line>"`. Pick a real place whose character fits this exact moment; be creative and don't reuse the places below.

- Broken: Taliban-occupied Afghanistan, Chernobyl, Pyongyang
- Rough: North Dakota, Oklahoma, Newark, the Mojave
- Middling: Delaware, Nebraska, Wisconsin, Ohio
- Good: Vermont, Montana, Lisbon, Kyoto
- Great: Hawaii, US-Annexed Iceland, Patagonia, the Amalfi Coast

The place is just a place; status goes in `--why`. Set it when a phase changes, when something breaks or lands, and in your final report. Be honest; the board shows it next to the facts. `ym vibe` shows your mission's current vibe and history.
