# yamnaya

`ym` hands your work to Claude Code managers and keeps you out of the loop until you are actually needed.
You type a goal once. A manager owns it until it is done, runs its own agents, answers their questions and checks its own work.
The board shows every goal as a mountain, with your queue of things only you can settle floating over it.

Antigravity uses the native `agy` CLI and its personal subscription. Sign in on each host with `agy`, then use `ym new --agy`, `ym goal --agy`, or `ym chief --agy`; the board's Tab selector also offers agy. `ym install` links the ym skill into Gemini's native global skill directory. Existing native Antigravity MCP configuration remains available to the child process. `YAMNAYA_AGY_MODEL` selects a native model; omitted means the account's current model.

Antigravity has one native login per host, without isolated profile pooling. ym discovers sessions it launches, persists the native conversation identity, and resumes that conversation. It does not discover unrelated native sessions or transfer conversations between agy and Claude/Codex. Native stream acknowledgements confirm delivery; an unconfirmed delivery remains uncertain and is never replayed automatically. Inspect subscription quota with `agy -p /usage`.

The board and ordinary usage reads observe persisted accounting. The collector runs in `ym serve`; `ym usage --refresh` explicitly collects new transcript usage. Discovery inventories are reused while transcript directories are unchanged, historical files are revisited within two minutes, and parsing uses at most two workers. A saved workstation launch target applies to CLI launches as well as the board; an unavailable workstation keeps its work queued there.

New launches wait when their machine has memory pressure, saturated processor load, manual throttling or less than 10% filesystem space. Their identities and requests survive restart. Background reconciliation never removes worktrees. `ym serve`'s automatic disk pass frees only what is provably dead (see `ym disk auto`); the wider cleanup stays the explicit `ym disk reclaim` and `ym gc`.

Supervisor follow-ups are durable actions, delivered through native control transports. Bookkeeping, stale briefs and repeated idle replies update status without prompting a model. The dispatcher rechecks current evidence, sends only to an available session and retains uncertain submissions for explicit recovery. `ym action list` and `ym action show <id>` inspect them; the accepting session uses `ym action accept <id>` and `ym action complete <id> --result "what changed"`. `ym action retry <id>` is an explicit recovery operation. Delivery attempts, confirmed delivery and agent acknowledgements are separate dated observations shown beside last observed activity. An actual manager wake includes bounded context about quiet workers and changes since the last acknowledgement; those observations never create a wake themselves. Waiting for acknowledgement and uncertain delivery remain passive status, without owner recovery chores or automatic replay. Requests for ended goals retire. Concrete delivery failures reach the responsible manager once; silence never starts a review turn. Messages from older versions whose authorship was not recorded remain readable in `ym item inbox`, and are excluded from terminal replay and relaunch prompts.

Linear works alongside GitHub: `ym linear connect` validates a read-only credential entered without echo and saves it in macOS Keychain, or a private file on Linux. `ym linear list`, `view`, `link` and `attention` expose cached issue context; automatic polling never activates an agent. Only explicit attention requests create owner inbox rows.

## Quickstart

    git clone https://github.com/project-kikkuli/yamnaya && go -C yamnaya install ./cmd/ym
    ym install --statusline
    cd ~/dev/some-repo
    ym goal "make the export endpoint stream instead of buffering"
    ym

1. ym builds from a clone because its `go.mod` replaces a module with a directory in the repository, which `go install ...@latest` refuses. After the first install, `ym update` does the clone and build for you.
2. `ym install` links the `ym` skill into `~/.agents`, `~/.claude` and `~/.codex`, and the skill, statusline and your rules file into every profile root; `--statusline` makes Claude Code's statusline record your limits.
3. `ym goal` records the ask in your words and starts a manager session for it on ym's own tmux server (`tmux -L ym`).
4. `ym` opens the board without starting background work. Start reconciliation explicitly with `ym service ensure` or `ym serve` on machines that execute work.

On the board you see the goal under **Goals**, moving. Its mountain grows climbers as the manager starts agents and camps as pull requests open.
**Needs you** stays empty until the manager hits something only you can decide. When the goal passes verification, its row under **Goals** reads done with the manager's summary.
Press `o` on the goal to open the manager and talk to it like any session.

## How work flows

    you -> goal -> manager -> agents
                    |
                  chiefs (optional, any depth) -> you

- **Goal**: one ask, in your words. States: moving, quiet, adrift (its manager or an agent is busy going nowhere), not observed (manager absent from the latest observation), verifying, stuck, done.
- **Names**: every goal and chief has a kebab-case name, unique on its host, that the board, briefs (`/b/<name>`), items, wakes and the feed show. `ym goal` asks a small Claude model to turn the ask into 2 to 4 words (the ask's first words when it cannot); `--name` picks one. A goal's manager goes by its goal's name. `ym goal rename <goal|chief> <name>`, or `N` on its row, renames it; its `goalN` or `mgrN` id still works everywhere a name does. Legacy names remain until explicitly renamed; service startup does not invoke a naming model.
- **Manager**: an interactive Claude session, or Codex with `ym goal --codex` (`tab` on the board), with a persistent identity. If its session dies, ym relaunches it with its prompt, its brief and every event it missed. It starts agents with `ym new`, which links them under it.
- **Agents**: ordinary Claude or Codex sessions. They ask their manager with `ym item add`, never you. When one goes idle, its last message lands in its manager's inbox once. A reply that adds nothing (no new commit in its worktree, no new ask, no failure or request to decide its last reply did not hold, and mostly the words of its last reply, a short still-waiting note, or one that opens by saying nothing is new) is recorded as `idle-again` with the reason, which `ym goal feed` shows, and only counted. ym cannot read the head of a session on another host, so its replies are never counted.
- **Chiefs**: a chief groups managers and other chiefs. It reads their briefs, steers them and hears their state changes. Work never waits on a chief. On the board, `c` opens the chief menu: `n` starts one (check its reports in a list of every goal and chief, then type its name and remit), `a` on a goal or chief picks the chief it reports to from a list, and `d` detaches it so it reports to you. From a shell, `ym chief "<name>" --over <id>,<id>` does the same as `c n`. Chiefs run in persistent coordination directories under ym state, outside their reports' repositories. An explicit `--repo` adds reference access and chooses its host; it does not set the chief's working directory. Existing chiefs migrate in their own conversations when idle, retaining their old worktrees.
- **Supervisors**: `Z` opens their board panel for creation, attachments, context and evidence. `ym supervisor intent --intent "<original ask and limits>" --over <manager>,<host/chief>` starts a local supervisor in its own coordination workspace. Attachments are independent of reporting lines and may overlap. `ym supervisor attach intent <target>` and `detach` change them without moving work. `ym supervisor show intent` prints original intent, corrections, reports and current evidence, marking unavailable or stale remote evidence. `ym supervisor context intent --text "<correction>"` appends owner context. A supervisor can preserve a received correction with `ym supervisor remember intent --text "<correction>" --source "<message reference>"`, attributed to itself. `ym supervisor report intent --assessment "<findings>" --uncertainty "<gaps or none>" --evidence "<primary source>"` records the evidence snapshot and context revision; repeat `--evidence` for each source. Supervisors can steer attached work, including reports under attached chiefs, using the existing revision/adoption protocol. They cannot launch execution or gain chief close authority. Evidence changes create durable actions; unchanged snapshots do not start model turns. Use `ym kill intent` or `ym revive intent` for its lifecycle. Execution continues when the supervisor or laptop is absent.
- **Steering**: `S` on a goal or chief, or `ym goal steer <id>`, saves the next numbered plan revision. The manager adopts it with `ym goal adopt <id> --revision N`. One durable adoption action carries the revision; missing adoption remains visible and escalates without repeated reminder prompts. A chief steers only reports below it. Steering a verifying goal cancels that verification; the next verifier judges the new plan.
- **Briefs**: `ym serve` shows automatic observations at `http://127.0.0.1:7477/b/<id>`: the goal and latest direction, dated activity and results, active workers, the five newest completed workers, pull requests and recent events. These update from the board without a model or an agent-written brief. Managers and chiefs separately record assessment, changes, uncertainty, next actions and dependencies with `ym goal brief`; each call creates a dated version. A chief page rolls up its reports. Staleness is visible status, never a request that starts another model turn.
- **Authority**: a manager decides everything about its goal. It merges its own pull requests only in repositories cleared by `ym goal authority`; elsewhere a green pull request lands in your merge queue. It writes to other people only with a model-name prefix.

The loop is code in `ym serve`, not instructions in a prompt:

1. **Notice.** ym records goal events without a model: agent finished, asked, stopped or adrift, PR opened, PR touched, PR dropped, CI red or green, a merge conflict with the base, review thread or decision, merged or closed, stuck, verifying, verified, failed verification.
2. **Act.** An unresolved question, worker report, failure, CI regression, merge conflict, review, plan revision or explicit timer can queue a durable action. Before native delivery, code checks whether that work still exists. The dispatcher waits for an idle, unpaused session with one live copy and keeps uncertain submissions from being replayed. A confirmed older delivery awaiting acknowledgement does not block a new report or answer. Routine observations and digests remain readable without starting a turn; idle acknowledgements and brief staleness never create prompts.
   Chiefs and managers use the same action ledger. Chiefs receive concrete unresolved actions from their reports, with the original event identity, while summaries remain available through `ym digest`, the board and stream feeds. Cross-machine delivery carries the same action and receipt through the durable relay. An uncertain submission is retained for inspection and explicit retry.
3. **Verify.** `ym goal done` moves the goal to verifying. ym checks the facts first, for every PR the goal owns: one the manager claims or the goal's agents opened (exited agents' included), merged, no red on the merge commit that is the goal's, no unresolved review threads. A job red on the merge commit passes once it succeeds on a later commit of the base branch that contains the merge (ym reads up to 6 of the newest 100); a job that finished red both on the merge's first parent and on a later commit, with no later success, is named in the fact as main's and never fails the goal; a job no later commit has finished but one is still running is rechecked like any running check, and so is one red later whose parent run is still in progress, because that run may finish red and make it main's; any other red job fails the goal, including one also red on the parent with no later result in the commits read. A job that did not run on a commit, or was skipped, neutral, cancelled, stale or awaiting action there, says nothing about it on that commit or the parent, and jobs match across commits by workflow and job name, or by status context. A PR someone else wrote (GitHub shows its author is not the account ym reads as) is only touched, as when an agent reviews it or pushes fixes to its branch: it shows in the feed and the goal screen as context and never holds up verification. `ym goal pr drop <goal> <pr-url> --why "<line>"`, or `X` on the goal, unties a PR from the goal for good; the goal's manager or you may run it, and it lands in the feed. Checks still running are rechecked every minute for up to 2 hours, then the goal shows stuck. Then a fresh session on the manager's harness, not the worker, gets your original ask and the evidence and records a verdict; ym takes it only from that session's own process, so no manager passes its own goal. A fail puts the goal back to active and hands the findings to the manager in its next wake. A verifier that dies, or runs 30 minutes without a verdict, is replaced; after 3 in a row the goal shows stuck. `ym goal show <goal>` prints every attempt with its checks and findings.
4. **Report.** Only a pass reaches you as done. Managers post progress lines with `ym goal update "<line>"`; they show in the goal's feed.

A completion attempt claims one work revision and scope. New goal-owned go authorization, assignment, or steering withdraws it atomically, including after done. For work authorized directly in chat, the manager runs `ym goal resume --source <stable-authorization-id> --reason "<work>"` before starting. This records work and does not grant authorization. Stable source IDs make replay idempotent. Routine updates, briefs, messages and reports leave the claim intact; dropped and killed goals stay ended until `ym revive`. Historical attempts remain available.

A chief above a goal at any depth, on any host, or the owner ends it with `ym goal close <goal> --as finished|superseded|abandoned --why "<reason>"`, or `d` on its board row. Managers and workers are refused, even on their own goal; a manager finishes with `ym goal done`. `ym kill` keeps no such check. Close tears down as kill does: manager, agents and verifier end, worktrees go, unpushed and uncommitted work is bundled for revive. Pull requests are untouched and open ones are listed. Unresolved owner decisions retain their identity and history after goal closure. Reopening does not restore them. A `goal-closed` event records disposition, reason, actor and open pull requests, and reaches chiefs. A live goal becomes `dropped`; a done or killed goal keeps its state and is acked. `--as finished` needs a verifier pass at the current work revision or `--override-verifier`, recorded as `finished-override` with no pass or done written, so only a pass still reaches you as done. Ended goals show in `E` and `ym goal list --archived` with disposition, reason, actor and age; `ym goal show` reads them too. `ym revive <goal>`, or `enter` in `E`, reopens any goal with a goal-closed event, and killed goals; a goal dropped because it moved host stays refused. Reopening moves it to active, whatever its state was. `ym kill` on a closed goal ends any sessions left and leaves its state alone.

Done goals leave the tree after 24 hours. On the goal's own host, `ym serve` also ends the sessions a verified done goal left behind, 24 hours after both its done and its last update, brief, steer or assignment. Nudges do not count. The goal stays done, with a `goal-archived` event. This happens once per done: `ym revive <key>` keeps a session up, and `ym revive <goal>` reopens the goal.

`ym new [--source <stable-work-id>]` registers an outstanding assignment before launch and prints its ID. Workers submit `ym goal report <assignment> --summary "<terminal result with commit/PR/evidence>"`. The manager reads `ym goal event <event>`, then runs `ym goal accept <assignment> --report <event>`. `ym goal assignments [goal]` and `ym goal show <goal>` list obligations and report IDs. Idle, process exit and ordinary replies do not complete an assignment. For a failed launch or exited worker, the manager records and accepts the terminal result or failure. Acceptance settles only that generation; completion waits for all outstanding assignments.

Before sending new work to an existing worker, run `ym goal assign <session> --source <unique-work-id> --reason "<work>"`. For native launches, first register `ym goal assign <planned-token> --planned --source <unique-work-id> --reason "<work>"`, launch, then run `ym goal bind <assignment> <worker-session>`. `ym new` handles both automatically. Remote launches persist the origin manager, assignment generation and report route. Workers use the same report command on the destination; relays deliver it to the origin ledger, where the manager accepts it. Nested launches wait for origin registration before starting. Remote starts require a live courier connection to the origin and destination; queued approvals only stage work. Killing the goal revokes pending launches and durably cancels work that started first. For native remote descendants, replay the same assignment source after approval before launching and binding. Replaying a registered launch source does not launch another process, including after failure; a deliberate new launch uses a new source.

Before accepting a pass, ym rechecks owned PR facts and atomically checks the current attempt, work revision, verifier identity, scope, owned PR snapshot and outstanding assignments. Stale verifier and supervisor writes cannot restore superseded lifecycle state. Existing databases retain all historical attempts; active legacy attempts bind their scope and PR snapshot when next supervised. No assignment obligations are inferred from historical process activity.

Silence changes displayed ages without starting a model turn, stopping a session or marking a goal stuck. Last movement records observed session activity and goal events; polling, waiting and an open ask do not advance it. Missing observations and failed host contact show the evidence available, without asserting that the manager or host died. Actual worker reports, owner answers, delivery failures and explicit timers retain their action routes. A session whose turn a usage limit ended keeps its own state; messages wait until the limit resets, or an hour when ym cannot read when that is. A supervisor that cannot receive an action produces one persistent recovery inbox entry.

Busy is not moving. ym reads each agent's transcript for signs it is going nowhere: the same failure in 5 of its last 20 tool results over 3 minutes or more with no file changed between (pending CI and empty searches do not count), its context compacted 3 times in a row within 15 minutes each with under 10 tool calls between, or 3 or more files written in a repository other than its own. That agent's row reads `adrift`, its goal stands adrift, and each episode becomes one goal event with the evidence for the manager and its chiefs. It reaches you only if the manager escalates. `h` lists every agent adrift now; `ym health drift` replays this machine's transcripts for past episodes.

## Turning ym off

`ym off` stops ym for a session, a goal or a chief so you can talk to it in its own chat. Run inside a session, `ym off` and `ym on` act on that session; from a shell, `ym off <session|goal|manager|chief>`. On the board, `z` toggles the selected row. A goal's flag covers its manager and every agent under it, including agents started later; a chief's covers the chief and its own agents, not the goals reporting to it; a session's covers it and the sessions it spawns.

While ym is off for a session:

- ym delivers nothing into it: no wakes, nudges, digests, answers, messages, steers or brief prompts. `ym send` and the board's `s` and `r` hold what you send for it.
- ym leaves it alone: no relaunch, revive, idle or quiet nudge, and no stuck row. Its goal stands `ym off` instead of stuck or quiet, and its sessions read `ym off`.
- ym commands run inside it fail with "ym is off for this session; reply in chat instead." These still work, since they only read: `ym`, `ym on`, `ym off`, `ym board`, `ym sessions`, `ym launched`, `ym waiting`, `ym item list`, `ym item show`, `ym goal list`, `ym goal show`, `ym goal feed`, `ym goal context`, `ym drift`, `ym profiles` and `ym phase show`. Commands that never open ym's state, such as `ym slot`, `ym usage` and `ym health`, work as usual.
- Events are still recorded. `ym on` hands each session it reaches again everything held for it as one message: its goal's events, the answers to its items and the messages queued for it.

## What reaches you

The **Needs you** queue is one ranked list, "do these, in this order", drawn the same on the board and the brief page: one line per row with its rank, verb, minutes, `!` for prod or clinical, what to do, then `✓` (the row does what it says with `a`: go ahead, answer with the rec, or merge your own pull request the queue lists as ready) or `▸` (open it). The score adds impact (prod or clinical 50, each piece of work blocked 20, merge-ready 15, else 5), age (1 an hour, at most 24) and a quick win (2 minutes or less, 10); ties go to the shorter row, a pin beats the score, and your own rank or snooze beats a chief's pin. Your own up and down (`,` and `.`, or `move` on the page) move a row exactly one place in the order you see and hold it against a chief; rows you stepped or stepped past keep that order among themselves while the rest still rank by score around them, so a new prod row can still arrive above them. Top stays top. An unknown time shows `?m` and stays out of the total. A row shows `▸`, never `✓`, when its words ask instead of answer, or when its goal has ended or its chief retired, since no one is left to act on the answer. On the brief page the `✓` acts too, by a form carrying a token this `ym serve` made, from the same origin, and only on the row as you read it: if its words or head changed, it does nothing. A `✓` on a closed decision or default answers `Yes: <the words on the row>`, not a rec you haven't read; opening the row shows the rec, and `accept rec` there answers with it. An opened row on the page also has `later` (1h, tonight, tomorrow, read on your browser's clock; on the board and CLI, the host's), `move` (top, up, down, your own rank as with `f`, `,` and `.`), `reply`, and `done` on a `▸` row with an item, through the same paths as `l`, `r` and `ym item answer`; a row whose goal has ended keeps those. `l` snoozes a row for 1h, tonight or tomorrow; snoozed rows fold into `later N`; unresolved owner decisions remain visible after their goals end. An ask to merge a pull request (a chore opening with "merge" whose evidence links one pull request) is that pull request's row: `mrg` with a `✓` when you can merge it, in `later N` with the reason when you can't, returning by itself when ready and closing itself once merged. The page and `ym item queue` also show rows from the item snapshots this host keeps of other hosts; a `✓` there queues the action for that host, and a row with no route to its host shows `▸` only. A row from a host read longer ago than `SnapshotLate` (2 minutes) folds into `later N` as `<host> offline <age>` and returns with the next fresh read. A pull request with both a merge ask and a review request has one row, the ask's. It holds only what needs you now, and each row leaves on its own once it is settled: an ask answered or dismissed, a pull request merged or closed, a review request withdrawn or done, a discussion resolved, a stuck goal moving again or passing verification, a permission prompt answered. It holds:

- stuck goals
- asks that climbed past every manager and chief
- explicit owner requests (`ym item add --to owner`) and document reviews (`ym item review <document> --question "<review request>" --rec "<recommendation>"`)
- pull requests ready for your merge, as `merge` rows with repository and number, CI, review state and title: every open pull request your GitHub account wrote, whichever session, goal or tool opened it, once it is not a draft, no check is running and every check's newest run passed, no review thread is open, the review is approved, and GitHub calls the merge clean, all as read within the hour. A goal's pull request stays with its manager instead in a repository `ym goal authority` clears. `ym serve` asks GitHub for your open pull requests every 5 minutes, so one leaves once merged or closed
- GitHub review requests addressed to you personally, not to your teams, with the pull request's title and who opened it
- Notion discussions and reviews addressed to you that no goal claims
- permission prompts
- managers' plan revisions you steered that they left unadopted, and relays another host keeps refusing

A session you started yourself that goes idle never lands here, whatever its last message says: its row under **Sessions you started** shows `idle · <its last line>`, with a dot while it has said something since you last opened it with `o` or `O`. When one of your sessions files an ask with `ym item add`, that ask does land here.

Open owner items remain visible when their source session exits or their manager starts a new session. The `I` view shows who owes each answer. Press `e` on a delegated item, or run `ym item escalate <id>`, to move that existing item to the owner without changing its id or source. An incomplete decision must be prepared with `ym item prepare` first. Press `V` on a review item to open its document. These requests are explicit records; ym does not infer them from agent prose.

It stays quiet because every ask arrives ready to decide:

- ym refuses a decision or default bound for you without a recommendation, and a decision without two options with their effects. Chores and go items need neither.
- ym attaches the goal, its manager, the work's pull requests with CI, recent agent activity and the goal's feed events you have not read, and `ym serve` refreshes them each cycle. The selected row sums it up in one `evidence:` line; `enter` shows what was tried, the evidence and the full context. Answering or dismissing one of the goal's asks, opening the goal or `ym goal feed` marks the news read.
- An ask that climbed to you past a stuck or retired manager or chief without a recommendation or options shows `unprepared`, with what is missing and who was told to fix it with `ym item prepare`. Asks from your own sessions are never marked unprepared.

A done goal never waits in the queue. It stays under **Goals** with its summary for a day after it passes verification, then leaves the board; `x` on its row, or `ym goal ack <goal>`, clears it sooner. Done, stuck and a relay stalling or recovering also raise a desktop notification; nothing else does.

Each goal row shows its standing, how fresh its brief is, the vibe its manager last recorded, its agents running and idle, its pull requests (open, CI green, merged) and CI state, its spend at API prices, how long since it started, its unread feed count, its ask and the manager's latest `ym goal update` line with its age. The vibe always shows; a narrow screen drops the elapsed time first, then the spend, then CI and pull requests. A chief's row leads with its name and shows its own session's vibe, agents, pull requests, spend and time since launch plus every report below it, then its goal count and its latest steer or brief assessment; its numbers win over that text on a narrow screen. Spend reads `$?` only while ym has not read usage for any of them. `enter` opens the goal with its feed and marks it read.

Every number on a goal or mission row is computed without a model, from transcripts, git, GitHub and ym's database, by the host the goal or mission runs on, each time that host's ym builds its board. A goal or mission on another host shows the numbers from that host's snapshot, so it reads the same here as there. A host still running a ym from before this snapshot format shows `no vibe` and `usage unknown` for its missions until it runs a current ym.

## The board

The footer shows the everyday keys; `?` lists every key.

Select a heading or row with `↑` and `↓`, then use `←` and `→` to fold or unfold it. This works on whole **NEEDS YOU**, **GOALS**, and **SESSIONS YOU STARTED** sections, repository groups, chiefs, goals, missions, sessions, crew and ask groups, and sections inside detail pages. `▸` means folded; `▾` means expanded. `←` on a folded container or a leaf selects its parent. `→` on an expanded container selects its first child. `enter` keeps opening or drilling into rows; on a heading it expands or selects its first child.

Killed rows start in a collapsed group with a count. Expanding it shows their history; active children remain visible outside killed parents. Space selects goal or session rows for bulk kill, and K reviews the selection. The confirmation lists the affected sessions and subagents before anything stops; changed targets require another review. The web board provides the same selection and review flow. Remote previews and confirmations run directly on each destination and compare the affected identities there. A changed target list or an unsupported remote version requires another review or an update; no stale kill is queued. Sections, repositories and chiefs start expanded. Goals and missions start folded to keep the overview compact; sessions, document-thread groups and detail sections start expanded, while item ask bundles and stale items start folded. Fold choices last for the current UI session, including nested choices when a parent is folded and reopened, and survive board refreshes. `/` filtering temporarily reveals matching branches. Arrow-key folds made during a search are temporary. Clearing the filter restores the saved folds and selects a visible ancestor when needed.

| Key | Does |
| --- | --- |
| `↑` `↓` | move |
| `←` / `→` | collapse / expand any container; when already collapsed / expanded, focus its parent / first child |
| `tab` / `shift-tab` | next / previous section: Needs you, Goals, Sessions |
| `[` / `]` | previous / next repository group, across goals and sessions |
| `<` `>` (`home` `end`) | top / bottom of the list; on agent pages, top / bottom of the text |
| `enter` / `esc` | open or drill in / go back |
| `r` | reply: answer an item; on a goal or chief, send it a message; on a session, send it a follow-up |
| `g` | go ahead: answer a go item with "PLEASE GO IMPLEMENT THIS" |
| `K` | kill a session, mission or goal, or retire a chief (one y/n naming what dies; see Killing) |
| `d` | close a goal: pick finished, superseded, abandoned or finished past the verifier, then type why |
| `c` | chief menu: `a` attach the goal or chief (and the selection) to a chief, or to you; `d` detach it from its chief; `n` new chief over the goals and chiefs you check |
| `b` | show the goal's or chief's brief |
| `n` | new goal: pick the repository first, then type it in your words |
| `/` | filter rows by text or host: `local`, this machine's name, a remote's full name or its `@nickname` shown on rows |
| `?` | every key; inside it `/` searches (live, case-insensitive, whole entries), `enter` keeps the filter, `n` `N` jump between matches, `esc` clears it and a second `esc` leaves |

Behind `?`:

| Key | Does |
| --- | --- |
| `N` | on a goal or chief: rename it inline, kebab-case and unused on its host, the same as `ym goal rename`; on any other row: new goal in that row's repository |
| `+` | new session of your own, no manager |
| `o` / `O` | go to the session's tmux pane / open it in a pane beside the board; `o` on an exited session, or a mission where nothing runs, resumes its latest launched session (on its host too) and goes in. A session in Terminal or iTerm2 comes forward in its own window and tab; one in your own tmux gets its window selected there and the terminal showing that tmux comes forward. When ym cannot read a tmux (it failed, was killed, or is missing), `o` says `can't read ym's tmux: <error>` with `Y`, then `r` to repair, and nothing is opened, ended or moved |
| `M` | move an idle session from a terminal ym does not own (Terminal, iTerm2, your own tmux) into ym: asks y/n, ends it in that terminal, resumes the same conversation on ym's tmux with the same harness and login, then opens it. A busy session, one ym launched, and one in a tmux ym cannot read are never moved |
| `space` | select goal and chief rows; `r`, `s` and `c` then act on every selected one |
| `s` | send a message to the goal, chief or session, like `r`; `tab` widens a chief to its subtree |
| `x` `l` `u` | dismiss, later, reopen an item; `x` also clears a queue row or a done goal |
| `W` / `V` | open the manager's served brief page / its registered artifact |
| `S` | steer a goal or chief: edit its plan in `$EDITOR`, saved as the next revision; on a mission, split it |
| `C` / `D` | new chief / detach from its chief, the same as `c n` / `c d` |
| `R` | relaunch a manager or chief |
| `X` | on a goal: untie one of its pull requests for good, with a reason, the same as `ym goal pr drop` |
| `z` | turn ym off, or back on, for the selected goal, chief, session or mission's session (see Turning ym off) |
| `T` | relaunch an idle session in the other harness |
| `B` | login profiles (see Login profiles); on a session, goal or chief, aimed at switching its conversation |
| `H` | hosts: each one's nickname, full name and state with ssh's reason when it fails; `i` installs or updates ym on one and keeps its `ym serve` running, `o` opens its board, `n` renames it (sets its nickname, empty for the default), `x` forgets it, `a` adds one; below, the relays this host still carries, `x` stops carrying one |
| `Y` | settings: `enter` on a row acts on it: restart ym serve, keep it running across reboots or stop keeping it, connect Notion (the token is typed hidden), which repositories' managers may merge, update ym |
| `G` | gc old worktrees and merged branches |
| `t` | goals by repository with each chief's reports nested under it, or every goal under its own repository |
| `e` `m` `p` `P` `v` | rename, merge, advance phase, set phases, set the vibe of a mission |
| `I` `U` `h` | every item, usage and limits, machine slots and load with agents adrift now and weekly health |
| `E` | everything ym launched, ended goals with how, why, who and when, and ended sessions; `enter` revives one with its worktree and work |
| `A` | hide or show the scene behind the board |
| `L` | switch the scene to the next theme (listed only in `?`) |
| `tab` (while typing a new goal, chief or session) | switch it between claude and codex; each of `n`, `N`, `c n` and `+` starts on the harness it used last |
| `q` | back or quit |

The selection stays on its row (pull request, review, doc, ask, goal or mission) through every refresh, however the rows around it move. When its row leaves the board, the selection moves to the next row in the same section, or the one above it.

On an empty board, the keys that need no selection still work: `B` `H` `Y` `E` `G` `I` `U` `h` `A` `L` `?` `/` `n` `N` `+`, so a fresh install adds its first login with `B`. Keys that act on a row (`enter`, `o`, `r`, `s`, `K`, `z`, `T`, ...) say "nothing selected".

**Goals** groups the goals that report to you by repository and lists every chief, with its reports nested under it, under **chiefs**, so `[` and `]` step through goals and sessions by repository alike.

Sessions you start yourself (`+`, or `ym new` from your own shell) have no manager. They are grouped by repository under **Sessions you started**. An idle one shows `idle · <its last line>` on its own row, behind a dot while that line is unread; `o` or `O` opens it and marks it read, and `r` sends it a follow-up. `ym waiting` still lists the idle ones whose last reply asks you.

A repository is its `origin` remote, so every clone of it, under any directory name and on any host, and every worktree of those clones, shares one repository row and one mountain range, with each session's host shown on its own row. A clone without an `origin` is a repository of its own. `--repo NAME` matches a clone's directory name or its origin's name, and picks the most recently used clone when several clones of one repository match.

`ym new` names the worktree and branch from the prompt, skipping text the agent already reads in its instruction files (`CLAUDE.md`, `AGENTS.md` and what they include) or got in an earlier prompt from the same parent, and ends the name with a random tag so launches in different clones never share a branch. `--slug S` names it exactly. ym discovers a goal's pull requests from its sessions' branches, their upstream branches on origin, and successful pushes, including an explicit refspec such as `HEAD:topic`. The local and remote branch names can differ. A rebased or amended branch keeps its pull request through its upstream or recorded push. An unrelated same-named branch in another clone does not claim it. A goal keeps tracking its pull requests after its agents exit, and pending CI counts as work in flight.

The board's header shows how many sessions run and in what state, how many goals there are, how many rows need you, each Claude and Codex limit window, and today's and this week's spend at API prices across every host. A spend above zero but under a cent shows as `<$0.01`. Slots, load and cores are on the health screen (`h`); the header keeps only warnings: throttling, overload and processes holding too much memory.

The usage rows list each login on each host: `local` for this host, `@nickname` for another, this host first, then the others by name. One account logged in on two hosts shows two rows, each with that host's number and age, so they can differ while one report is old. Rows wrap to the width and keep their numbers on screen; `U` lists the same rows.

## Machine slots

Agents share one machine, so ym limits heavy commands to one slot per two available cores and one per 4 GiB of available memory, using whichever gives fewer slots. It first reserves two cores and a quarter of memory (at least 4 GiB) for the host. A 12-core, 24 GiB Mac has 4. `ym slot -- <command> [args...]` waits for a free slot, runs the command at niceness 10 (`--nice N` changes it) in its own process group, and gives the slot back once the command and anything it left running in that group have ended; an interrupt or termination passes to the whole group, and the command's exit status is ym's. Every agent ym starts is told to run test suites, builds and long jobs this way. The slots are the lock files in `~/.local/state/agent-slot` (`$XDG_STATE_HOME/agent-slot`) that the `agent-slot` script also takes, so both draw from one pool; a slot the script holds shows as `agent-slot (no details)`.

Each slot sets its worker budget to `(physical cores - 2) / slots`, rounded down, with a minimum of one. On the 12-core, 24 GiB Mac, four slots each get two workers, leaving four cores and 8 GiB outside the slot budgets. Smaller inherited limits are kept. Commands inherit these settings:

| Tools | Worker settings |
| --- | --- |
| Go | `GOMAXPROCS`, `GOFLAGS=-p=N` |
| Make and CMake | `MAKEFLAGS=-jN`, `CMAKE_BUILD_PARALLEL_LEVEL` |
| Cargo and Rayon | `CARGO_BUILD_JOBS`, `RAYON_NUM_THREADS` |
| pytest-xdist | `PYTEST_XDIST_AUTO_NUM_WORKERS`, for `-n auto` |
| Node | `UV_THREADPOOL_SIZE`, `NODE_OPTIONS=--v8-pool-size=N`, `npm_config_jobs` |
| Native and Python builds | `OMP_NUM_THREADS`, `OPENBLAS_NUM_THREADS`, `MKL_NUM_THREADS`, `NUMEXPR_NUM_THREADS`, `POLARS_MAX_THREADS`, `UV_CONCURRENT_BUILDS`, `MAX_JOBS` |

Existing Go, Make and Node options are retained; inherited Make jobserver descriptors are removed because the slot starts a separate worker budget. These are worker defaults, not a CPU or memory quota. Command-line options and settings inside a shell command can override them. Tools without a worker environment variable need their own flag, such as Jest's `--maxWorkers=2`; use an explicit bounded count for pytest-xdist's `-n` too. The `agent-slot` script shares the locks but does not set these worker limits.

`ym slot --lane yamnaya-test -- nice -n 19 go test -p 2 ./internal/slot/...` also takes the named lane. Commands using the same lane run one at a time across worktrees, oldest first. A lane waiter appears in `--status` and waits before taking a machine slot, so other lanes can use the pool. The command holding a lane takes the next free slot ahead of commands on no lane; those take slots oldest first, behind any live lane holder waiting for one. A job its own low filesystem holds back keeps its place without holding up those behind it, and says so on its waiting line. A waiter or holder that dies gives up its place at once, even after SIGKILL. Lanes are released when the command and its process group end, including after interruption.

`ym slot --status [--json]` lists the capacity, workers per slot, the load average, each holder with its command, pid, session, how long and where, and each waiter, including their lane names, which of them holds the lane and each waiter's place in line for its lane or a slot. The board's health screen (`h`) and `ym goal list` show the holders and waiters with each holder's goal and session name, but not who holds a lane or the places in line, and `ym goal list` marks the agent holding or waiting for a slot. When the one-minute load average passes one and a half times the physical cores, the header gains a red line naming the load and the three sessions, or programs outside any session, using the most processor time.

`ym serve` also watches load every five seconds, independently of goal reconciliation. When the one-minute load stays above twice the physical cores for a minute, it lowers CPU-consuming child jobs under ym-launched agents to niceness 15, heaviest first, including their job children. Tool jobs beneath a shared Codex app-server belong to a launched session when their `CODEX_THREAD_ID` names it or their working directory is inside its worktree. Agents, shells, the board, ym serve, other terminals and processes outside those agent trees keep their priority. Already lower-priority jobs keep it too. Each affected goal's manager receives one line per overload episode naming its top consumers. Detached jobs whose agent ancestry is gone are outside this control.

While memory pressure from agents passes its hold bar during an overload episode, new `ym slot` acquisitions wait without occupying a machine slot unless the pool is idle, and remain visible as waiters. Processor pressure lowers priorities only: slots stay open, since the slot cap and niceness already bound what jobs take. The episode clears after three continuous minutes under the hold bars. The header and `ym slot --status [--json]` show observation, holding and recovery; in the JSON, `pressure.Holding` also covers processor pressure, and `slots_wait` says whether the memory hold refuses a free slot now; `disk` and each waiter's `disk_low` name a low filesystem holding back that job. Only jobs whose `TMPDIR`, `GOCACHE` and working directory are on other filesystems can still get slots. Only the `ym serve` of a home's own state directory watches pressure: a serve scoped to another `YAMNAYA_STATE_DIR` leaves the machine's `overload.json` alone. State and notification identities survive serve restarts. Child jobs finish at their lowered priority: macOS does not let an unprivileged process restore a lower nice value, so ym leaves agents and shells unchanged and never kills, stops or restarts a process to recover.

### Blanket throttle

When the machine is drowning (memory full, swap thrashing, the board beachballing), press `Q` on the board or run `ym throttle`. It stops every ym-launched agent on this host and every process under it with SIGSTOP, parents first: they use no processor and allocate nothing, so load falls at once and macOS can compress or page out their memory instead of fighting them for it. A bold red `THROTTLED` line heads the board while any agent is paused. `Q` again, or `ym unthrottle`, continues them with SIGCONT. `ym throttle <session|goal|chief>` and `ym unthrottle <...>` pause or resume just those agents, with the same scope as `ym off`. ym itself, tmux and the session that runs the command keep running; sessions in other terminals and on other hosts are untouched. While `ym throttle` without a ref is on, `ym serve` resumes, relaunches and nudges no agent, manager or chief, including after a reboot or when any `ym` command restarts serve, so agents that were not running stay down too; a scoped throttle holds just the sessions it paused. `ym throttle` itself never starts `ym serve`. Paused agents never count as hung, and the hung clock restarts when they resume. A request an agent had in flight may time out while it is stopped. State lives in `throttle.json` beside the slots, so it survives a ym restart.

Any process holding more than a quarter of the machine's memory gets a red header line (`memory: script pid 41 holds 26 GiB, 41% of RAM, for 51m, under csv-export w1`), on another host's board too, tagged with that host. When it runs under an agent, ym tells that agent's manager once, with how to end it. ym never stops it itself.

## Themes

The board floats over a scene of your work, drawn in one theme at a time: mountains by default. Every theme shows the same things: each repository or chief as a group, each goal or session you started as a unit with its progress, its agents (busy, waiting on you in red, resting), its pull requests by gates passed and CI state, its weather, a blinking alert when something waits on you, a marker on the selected row's unit, and a short kill animation (at most 1.5 seconds, never delaying the kill) before a killed unit leaves. `L` switches to the next theme and `ym theme <name>` sets it from a shell; ym keeps the choice in its state. `?` explains the current theme's pictures, generated from the theme itself. The scene starts hidden: `A` shows or hides it, `NO_COLOR` leaves it out, `YM_REDUCED_MOTION=1` holds it still. While hidden it costs no drawing and no ticks. ym sends the scene only as fast as your terminal takes it in, so it rises from the bottom row up when shown again and a key never waits behind it. Adding a theme is described in `internal/scene/THEMES.md`.

### Mountains

Each repository is a range and each goal a peak. Busy agents climb the west face, red when stopped on you; pull requests are camps on the east face at the gate they reached (open, CI green, reviews resolved, merged). A red flare rises from work that needs you. Clouds mean quiet, a storm a failing check or a stuck goal, an eruption a dead manager, a green flag on the summit done, an avalanche a kill. Red marks only an agent waiting on you, a flare and failing CI, and every sign keeps at least 3:1 contrast with what is behind it at any hour. The sky follows your local clock.

| Sign | Meaning |
|---|---|
| `λ` | A busy agent, climbing the west face, pale yellow at night and dark blue by day. The leader stands higher the more is done. |
| red `λ` | An agent stopped and waiting on you. Always red. |
| `▴ N resting` | Idle teammates that stay on the mountain. |
| `▲` | A pull request camp on the east face, higher for each of its six gates passed: branch, commits, pull request, CI, threads, merged. |
| green `▲` / red `▲` | CI passed / CI failing. |
| gold `⚑` | A merged pull request. Several collapse to `N merged`. |
| green `⚑` on a summit | The goal is done, or every pull request is merged. |
| red `│ ✸` | A flare: something waits on you. It blinks and the name turns red. |
| Clear | A goal that is moving or verifying; a session with an agent at work or waiting, or with both a teammate and a pull request. It outranks Summit while an agent is busy. |
| Clouds | A goal with no observed movement for 30 minutes or adrift; a session with no working agent, or with pull requests but no teammate. |
| Storm: dark cloud, rain `╱`, lightning | A stuck goal, or a pull request with failing CI. |
| Eruption: lava, smoke, embers, no climbers | The manager's session died and has not come back. |
| Summit: glow and halo | Goal done, or a session whose pull requests are all merged with no one on the mountain. A group is at its summit only when all its members are. |
| Sky tint | Where peaks overlap, Eruption beats Storm beats Summit beats Clouds. |
| `▾` | Over the selected row's peak or range, its name lit. |
| Avalanche | A killed unit: snow pours down the peak and buries it, then the peak is gone. |
| Sun, moon, stars, lake, pines, fog, wisps, drifting clouds, far ridges, rim light | Decoration only. Sun, moon and stars follow your clock. Colors never mark a goal or repository. |

### Islands

`ym theme islands`. The board seen from above: each repository is an archipelago and a chief's goals ring a pale lagoon. Each goal is an island, bigger the more agents and pull requests it has, with a sand rim, a green interior and hills; it greens from the hills down to the beach as work gets done. Islands keep their place from frame to frame. The light follows your local clock.

| Sign | Meaning |
|---|---|
| `▸` `◂` | A busy agent: a named boat sailing round the island, its wake behind it. |
| red `▸` under red `✶` | An agent stopped and waiting on you, moored off the south shore. Always red. |
| `▪ N resting` | Idle teammates, under the island's south shore. |
| `□` | A pull request: a dock at the shore for few gates passed, a building further inland the more it passed. |
| green `■` / red `⌧` | CI passed (lit) / CI failing (damaged). |
| gold `♜` | A lighthouse with a turning beam: merged pull requests, `N merged` for several. |
| `⚑` on the summit | The goal is done, or every pull request is merged. |
| red `✸ SOS` | Something waits on you. It blinks and the name turns red. |
| Clouds / Storm | White clouds and their shadows drifting over / a dark storm cell with rain `╱` and lightning `ϟ`. |
| Eruption | The island turns volcano: ash, a lava crater, lava down its flanks, smoke and embers. |
| Summit | A full harbor: gold piers `╤` all round the shore in golden shallows. |
| `▾` | Over the selected island or archipelago, its name lit and the island's shore outlined. |
| Sinking | A killed unit: the sea rises over the island and rings ripple out, then it is gone. |
| Ocean depth, swell and crests `~`, surf on the shoals, beaches, hills, lagoon color, glint `·` | Decoration only. |

The percentage beside a name, and a mission's "done" bar, is (finished crew + gates passed) / (crew + 6 × pull requests and pushed branches not closed). Crew is every agent beyond the main session, and finished means no longer busy or waiting. A verifying goal shows at least 90%, a done goal 100%, and a merged group the mean of its members.

### Civilizations

A strategy-game world map seen from above. Each repository is a continent, named over its coast; each chief is an empire, a dashed border round its continents with its name on the top edge, and a nested chief's continent has a dashed border of its own inside it. Each goal is a civilization on the continent: its capital, its road, its cities, and a tinted territory that spreads east from the capital as the work progresses. Land and sea darken and light with your clock.

| Sign | Meaning |
|---|---|
| `goal 50%` over a capital `⌂` | A unit and its progress; its territory is wider the more is done. A crowded continent folds civilizations into `N civs`, a crowded map continents into `N continents`. |
| `♞` | A busy agent, a unit marching along the road, pale yellow at night and dark blue by day. |
| red `♝` | An agent stopped and waiting on you: an envoy standing still at the capital's west gate. Always red. |
| grey `♙N` | Resting teammates under the capital, with how many when more than one. |
| `∘` `▪` `■` `▣` | A pull request: a city off the road, a hamlet growing to a town, a city and a citadel for each of its six gates passed. |
| green city / red city on embers | CI passed / CI failing: a thriving or a burning city. A crowded civilization shows its burning cities first. |
| gold `♜` | A merged pull request: a wonder. |
| gold `♛` | The capital crowned: the goal is done, or every pull request is merged. |
| red `⚑` | A blinking envoy flag over the capital: something waits on you. The name turns red. |
| `▾` | Before the selected row's civilization, continent or empire, its name lit. |
| `░` | Clouds: stagnation, a grey fog of war over the civilization. |
| `⚔` on a dark pall | Storm: war or plague. |
| `▖▝` rubble, `^` fires, the capital a ruin `Π` | Eruption: sacked by barbarians; the manager is down. |
| Gold border shimmering round the territory | Summit: a golden age. |
| Cities razed `∩`, the capital a ruin `Π` | A killed unit: the civilization falls and its territory fades to rubble and bare land, then it is gone. |
| Ocean, waves, coasts, unnamed islands, forests `♣`, mountains `▲`, roads `─`, territory tints | Decoration only. Tints only tell neighbors apart; colors never mark a goal or repository. |

### Moai

An island coast. Each repository is an ahu, a stone platform with its name cut in it and a cove of sea at its foot; each chief is a ceremonial site, its ahu side by side over a `╰─ name site ─╯` line. Each goal is a moai on the ahu, carved out of its block as the work progresses: a rough block under a third, then the face, then the whole figure. Sun, moon, stars and the Milky Way follow your clock.

| Sign | Meaning |
|---|---|
| `goal 50%` over a moai | A unit and its progress. A crowded ahu folds moai into `N moai`, a crowded screen ahu into `N ahu`. |
| yellow `λ` `ʎ` | A busy carver swinging an adze beside the moai, stone chips flying. |
| red `λ` | An agent stopped and waiting on you, standing still at the moai's left. |
| grey `∩` | A resting carver sitting at the right end of the moai's place. |
| `■` on the grass | A pull request, further right the more of its six gates it passed; green when CI passed. |
| red `▞` | A cracked stone: CI fails. |
| brown-orange `●` | A merged pull request: a pukao topknot of scoria at the right end of the stones. |
| red `✸` over `▲` | A blinking signal fire: something waits on you. The moai's name turns red. |
| `▾` | Before the selected row's moai, ahu or site, its name lit. |
| `░▒` | Clouds: sea mist over the moai's head and the grass. |
| `╱` and `^*` in the cove | Storm: rain, and storm surf crashing below the ahu. |
| Toppled moai in dust | Eruption: the manager is down; only red carvers stay. |
| Coral eyes and a pukao on its head | Summit: the whole moai stands on its ahu facing inland, done. |
| Moai falls into the cove | A killed unit: it leans, topples off the ahu and goes under in a splash, then it is gone. |
| Sun, moon, stars, Milky Way, hills, grass tufts, sea, the grain of uncarved stone | Decoration only. Colors never mark a goal or repository. |

### Stocks

A trading screen. Each repository is a sector panel and each chief an index panel showing the average of its goals. Each goal is a ticker: a symbol made from its name, a price that is its progress (0 to 100), and a price line ending at that price. Busy agents are volume bars, pull requests are candles, and the weather is how the ticker trades. The top bar shows the market session for your clock.

| Sign | Meaning |
|---|---|
| `SECTOR` / `INDEX` bar | A repository / a chief, with its goals' average price. |
| `FLFM 50.00` | A ticker and its price: the unit's progress. |
| `▅▅` | A busy agent, a volume bar that pulses under the line's end; names sit on the left. |
| red `!!` | An agent stopped and waiting on you. Its name is red too. |
| grey `▁▁` | A resting teammate. |
| candle right of the chart | A pull request, taller for each of its six gates passed; green when CI passed, red when CI fails. |
| gold candle with `⚑` | A merged pull request (a dividend). |
| `100.00` | Done: the price at the top. |
| red `!! NEEDS YOU` | Something waits on you. The ticker's top row flashes red. |
| `▸` and `▌` | The selected row's ticker or panel, its top row lit. |
| `FLAT` | Clouds: the line levels off, grey. |
| violet `CRASH` | Storm: the line spikes and plunges. |
| `HALTED` and a striped banner | Eruption: trading stops. |
| `ATH✦` | Summit: an all-time high, a gold star with sparks. |
| `DELISTED` | A killed unit: its line flatlines and its name strikes through, then it is gone. |
| Clock and session, ticker tape, the line before now, the change after the price, grid dots | Decoration only. Colors never mark a goal or repository. |

### Anthill

A cutaway of the ground: mounds on the surface, nests and tunnels below. Each repository is a colony whose mounds are linked by a gallery underground, its name under the gallery; a chief is a supercolony whose colonies' galleries run deeper and rise to join its own. Each goal is a mound over its nest: progress raises the mound and spreads the brood comb under it. Pull requests are chambers off the shaft, deeper for each gate passed. The sky follows your clock.

| Sign | Meaning |
|---|---|
| amber `ж` | A busy agent, an ant marching up and down the shaft and along the gallery. |
| red `ж` | An agent stopped and waiting on you, standing still beside the top of the shaft with its name in red. Always red. |
| grey `ж N resting` | Idle teammates curled in the brood comb. |
| `○` | A pull request chamber, deeper for each of its six gates passed, its number beside it. |
| green `●` / red `▒` | CI passed: a stocked chamber glowing green / CI failing: a collapsed chamber full of red rubble. |
| gold `◆` | A merged pull request: a chamber of stored food sealed off from the shaft. Several collapse to `N sealed`. |
| `ψ` over a full mound | The goal is done: winged alates fly off it. |
| red `Ж` | Something waits on you: a big red ant blinks at the entrance, red alarm rings pulse out, and the name turns red. |
| `▾` | Over the selected row's mound, its name lit; a selected colony reads `▸ name ◂`. |
| Clouds | A haze of brown dust drifting over the mound. |
| Storm: rain `╱`, flood | A rain cloud over the mound and flood water seeping down the shaft into the chambers and gallery. |
| Eruption | An anteater beside the mound, its tongue raiding down the shaft. |
| Summit | A warm glow round the full mound. |
| Kill | The mound is flattened into a puff of dust and its nest and tunnels cave in, then it is gone. |
| Sun, moon, stars, grass, soil layers, roots, pebbles, the brood comb's cells | Decoration only. Colors never mark a goal or repository. |

### Subway

A transit map: each repository is a network in its own tinted district, each goal a colored line with a lettered badge, its name and progress at the left end. A chief is an interchange, a white capsule its goals' lines all run through, marked `⇄`. Line colors only tell lines apart and are never red. The map is cream paper by day and dark at night, by your local clock.

| Sign | Meaning |
|---|---|
| ` A ` badge, name, `NN%` | A line. The thick track reaches as far as the work is done; the rest is thin, still being built. |
| `▐█▶` | A busy agent: a train running along the line. |
| red `▐!▌` | An agent waiting on you: a red train stopped on the line. Always red. |
| `▭N` | Idle teammates: trains parked in the depot. |
| `○` | A pull request: a station, further along the line for each of its six gates passed. |
| green `◉` / red `✕` | CI passed / CI failing. |
| `●` in the line's color | A merged pull request: a filled station. |
| `◎` / gold `★` | The terminus; a gold star when the line is open (done). |
| red `!` at the terminus | Something waits on you. It blinks and the line's name turns red. |
| Clouds | Delays: grey cloud drifts over a faded line. |
| Storm | A service disruption: dark cloud, rain and lightning `ϟ`. |
| Eruption | The line is suspended: broken grey track, an amber `╳` barrier, smoke, no trains running. |
| Summit | The grand opening: gold sparkles round the terminus. |
| `▸` | Before the selected row's line or network, the line lit. |
| Line closes | A killed unit: its stations dim and the track erases from the terminus back. |
| Paper, river, district tint, line colors | Decoration only. |

## Remote hosts

    ym remote install <host>       (or H on the board, then a)
    ym remote <host>
    ym remote repair <host>        (or H on the board, then r on the host)

`ym remote install` cross-compiles ym from the source embedded in your binary (needs `go` locally), copies it to `~/.local/bin/ym` on the Linux host and runs `ym install --statusline` there. It also hands the host your account pool, described below. Every host `ym remote` reaches is remembered once ssh has reached it, so a mistyped host or a word such as `list` is never kept: the board, `ym sessions` and `ym waiting` show its sessions and items labelled with the host's nickname. A host's nickname defaults to the shortest dash-separated tail of its first DNS label that no other host shares (`@rajatsmachine` for `prod-forge-ws-rajat-mehndiratta-rajatsmachine.exe.xyz`). `ym remote rename <host> <nickname>` changes it, by the host's full name or current nickname; with no nickname it restores the default. No two hosts share a nickname. Wakes, asks, goal feeds and `ym item` text name a host by its nickname too (`@rajatsmachine/fix-export`), and any command takes `@nickname/<id>` where it takes `<host>/<id>`. The board names a host only by its nickname, on rows, in Needs you, in the header's `hosts` and usage lines, and in its usage screen; `H` shows each host's nickname beside its full name. `ym item list --all` also lists that host's items answered or dismissed in the last week, each with its history as that host kept it, so you see what became of an answer you sent there. Another host's board is read from the snapshot that host's `ym serve` writes every cycle, so a read never makes a loaded host build a board. The header's `hosts` line says how each host stands in a word: `@box ok`, `slow 40s` while a read has run over 5 seconds without timing out, `no answer 12m` once a read times out or ssh fails, `contact failed` when its first contact attempt failed, `checking` before the first read, and `snapshot 9m old` when the last observed board is nine minutes old. `H` shows the full state, with when the host last answered and ssh's reason. The `hosts` and `usage` lines always fit the terminal: a line wider than the screen continues on the next one, indented under its label, breaking only between items, so nothing is dropped or cut. None of these holds up the board. Every ssh ym runs to a host shares one connection, kept ten minutes after its last use (its socket is `/tmp/ym-<uid>-<hash>`), so board reads and relays skip the ssh handshake. A host's ssh front end can stall for up to half a minute and then answer, so a connection attempt gets 35 seconds, a connection ends after 30 seconds of silence, and a read gives up after 40 seconds. A read that gives up keeps the shared connection; one that ssh failed on ends it, so the next one starts fresh. A session you open runs on an ssh connection of its own, so ending the shared one never closes it. Opening, killing, sending and answering run through ssh on that host, and never hold the board: the row says what is running (`killing… 3s`), then how it ended, or `kill failed: <why>`. On a host whose latest read went unanswered, a kill or a send is queued at once instead, and its row says `kill pending since 2:04PM: @host not answering: no answer 12m; H shows why` until `ym serve` delivers it, within a cycle of the host answering again, whether the kill named the session by its launch key, its short id or its full id; opening a session there fails at once with that reason. A kill or send that loses the host partway is queued the same way. A second kill of the same session while one is pending reuses it, and a kill whose session already ended there counts as done. Sessions on this host go through the same path and show the same row states. Opening a session shows its agent's pane, even when the session also holds a shell window, running or exited, that someone opened in it. Detaching from a remote session you opened from the board (C-b d) brings you straight back to this host's board. `ym remote forget <host>` stops showing it.

**Account pool.** The owner's host (the one no other host carries) is the source of every Claude and Codex login and rules file the other hosts use. Every claude.ai and ChatGPT login there, the default and each `ym profiles add`ed one, reaches each host as a profile with the same id, or the account's email as the id for the default, with its refresh token blanked, so no host can rotate it. The owner's host refreshes a Codex login once its access token has less than 3 days left and a Claude login once it has less than 6 hours, under Claude Code's own refresh locks and into the keychain item or file the CLI reads, so its own CLIs and ym never rotate a login against each other. The hosts keep working that long while the owner's host is off. Each relay reply names the pool the host holds, and the owner's host sends its pool over a separate ssh call only to a host whose pool differs; removing a profile there removes it from every host. The same push copies the rules files listed one per line in `~/.config/yamnaya/rules` (default `~/.claude/CLAUDE.md` and `~/.agents/AGENTS.md`), with every file they `@`-include, to the same paths under each host's home.

Copying and links work in a session as they do in a plain terminal, on this host's tmux server and on another host's, whether your terminal runs ym directly or inside your own tmux or screen. ym's tmux server takes what an agent copies (the clipboard escape sequence, OSC 52) and what you select with the mouse, and passes links (OSC 8) through to your terminal. On macOS every copy also goes to the pasteboard through `pbcopy`, since Terminal.app ignores OSC 52. A remote session you open from the board, with `ym open` or through `ym remote <host>` copies to this Mac's pasteboard too (ym runs the host's side as an `xterm-256color` terminal so its tmux sends every copy and link), and a link to a port on that host's own localhost, such as a dev server on `http://localhost:3000`, opens here when you right-click it: ym first forwards that port over the shared ssh connection when the port is free on this Mac. A link the host only prints forwards nothing. A session you attach to with your own `ssh host tmux -L ym attach` gets the tmux side only, so on Terminal.app its copies stop at tmux; open it through ym instead. After ym changes this config it applies it to the running server, so sessions already running pick it up; reattach a session to pick up a change in what your terminal is sent.

In Terminal.app:

- **Copy**: drag to select. Claude Code's fullscreen view takes the mouse and selects and copies on release itself (double-click copies a whole word or URL); in a session whose agent leaves the mouse alone, tmux selects and copies on release. Either way the text lands on the pasteboard, on this host and from a remote session. Hold `Fn` while dragging for Terminal.app's own selection, then `Cmd-C`.
- **Paste**: `Cmd-V` reaches the agent as one bracketed paste, through every tmux on the way.
- **Links**: right-click a link to open it in this Mac's browser, from a session on this host or a remote one. It opens the whole URL even where the agent wrapped it across lines, whenever the agent marks it as a link (OSC 8), as Claude Code's fullscreen view does. Terminal.app itself never shows OSC 8 links, and while tmux takes the mouse a `Cmd-click` reaches tmux at most as a plain click, since the mouse protocol has no Cmd key, so it does not open links in a session. From a remote session a link opens only for a right-click made in this terminal: ym sits between your terminal and ssh, sees which cell you right-clicked (outside a paste), and opens the first link the host asks it to open within 2 seconds, and only when the host names that same cell. A program on the host that only prints a request opens nothing. One that runs as your user on the host and watches its tmux for your right-click can still, within those 2 seconds, have the click open its own link instead, once per click.

The board's brief page (`b`) wraps long lines and keeps every URL whole and linked rather than cutting it off.

Goals across hosts:

**Repairing the way to a host.** `ym remote repair <host>` (by full name or `@nickname`; `r` on a host under `H` runs it with each step shown as it ends) checks, in order: DNS, the route and interface to the address (such as a Twingate or Tailscale tunnel), whether that VPN client runs and is connected (Twingate through its macOS network service or its Linux CLI, Tailscale through `tailscale status`), a TCP connect to port 22 with its time, the ssh banner, ssh login in batch mode on a connection of its own, ym's shared connection, then ym's version on the host and whether its `ym serve` runs and cycles. It clears a stale socket, drops and rebuilds a shared connection that carries nothing, and runs `ym remote install` when the host's ym is missing, another version or its serve is down. It ends with one line saying what is wrong and what to do. When port 22 does not answer it also tries the provider's own ssh front ends (the domain's apex, and `exe.dev` for `*.exe.xyz`) and, behind a VPN, the host's public address from 1.1.1.1, so the line tells a dead VPN route (`Twingate route to 100.104.0.0/16 is down: open Twingate and reconnect (exe.dev's and exe.xyz's ssh gateways are also unreachable, so this isn't your VM)`), a whole provider down, and just this VM down apart. While a host is not answering, the header's `hosts` line adds `· H r to repair` after it.

- A goal runs on the host where it starts, supervised by that host's own `ym serve`, which `ym board`, `ym goal`, `ym chief` and `ym new` start there.
- A goal, chief or session always starts on the host that holds its repository. `N`, `+` and `C` on a row from another host start there without `ctrl+t`, and `ym goal`, `ym chief` and `ym new` given a path this host lacks but another host's board shows run on that host, queued when it does not answer. A goal recorded here in another host's repository is moved there the next time ym would start its manager (launch, relaunch, revive, refresh or supervise): the goal starts on that host and this copy is dropped, so the board shows it once, tagged with its host. `ym remote install` also keeps it running across reboots (`ym service keep`, see Background service), so a remote goal moves with no board open anywhere.
- The board shows every host's goal tree as one, each remote manager or chief tagged with its host and standing as that host reads it. A remote goal's feed shows on the board, and its done or stuck notification appears on the host you sit at.
- A remote goal's brief shows on the board and in `ym goal list` with its version and whether it is behind, as that host's snapshot gives it. `b` shows it, and `W` opens its page at `http://127.0.0.1:7477/b/<host>/<id>`, read from that host within five seconds or else from the last snapshot ym read, with its age. Only the latest version comes from another host.
- On a host another host carries relays for, the brief links ym gives its managers name the host, `http://127.0.0.1:7477/b/<host>/<id>`, which opens both there and here, since each `ym serve` shows its own briefs under its own name. Copying an older unqualified link (`/b/<id>`) from a remote session through ym rewrites it to that form, because the same port here belongs to this host's serve.
- A chief can oversee managers and chiefs on other hosts, named `<host>/<name>`: `ym chief attach <host>/fix-login platform`, `ym chief attach fix-login <host>/platform` or `ym chief --over <host>/fix-login`; `<host>/<id>` still works. Asks climb to it across hosts, its answers come back, and it and every chief above it hear its goals' state changes. `ym goal send`, `relaunch`, `drop`, `ack` and `feed` take a remote name or id.
- A chief may steer a goal any number of hosts below it. When the chain leaves the goal's host, `ym goal steer` says the steer lands once the next chief's host confirms the steerer is above it; a chief the goal does not report to is told the steer was refused.

Hosts talk through relays:

- Each host keeps every ask, message and command bound for another host until the receiving host acts on it. This host's `ym serve` trades relays with each remembered host every cycle in one ssh round trip, passing on what is bound for a third.
- A relay that fails where it lands (a command that hit a locked database, say) stays with its sender and is sent again every cycle. `ym relay` lists what this host still has to carry, a refused one with `refused there: <why>`; `ym relay drop <seq>` stops carrying one another host keeps refusing.
- A host that cannot be reached keeps working on its own and keeps its relays. The board shows it unreachable with its last known sessions and goals, and what it held takes effect once when it is back.
- Pending relays retain their creation times until delivery. Their age does not declare a host outage, wake a model or notify the owner. Delivery refusals and errors retain their explicit failure handling. Legacy silence-only relay chores are dismissed without changing the queued commands.
- Each round trip also carries the calling host's limits and spend. A host that cannot reach the caller shows them on its usage rows and spend total, and nowhere else: ym does not ssh to it, launch on it or list it under `H`, and failover ignores its rows. `ym remote rename` names it and `ym remote forget` removes it, by its full name or nickname, until it reports here itself or `ym remote` reaches it. Where a host is read too, the read wins until it stops answering.
- Hosts also pass on the reports they hold for others, and a called host hands back its own from its last board snapshot, so every host's usage reaches every board any chain of round trips connects. A report is keyed by its machine and the newest wins, so each machine counts once and never hears its own back. A host on an older ym sends no machine id: its rows stay on the host it reached.

## Background service

`ym serve` runs the loop above, refreshes pull request status, polls your GitHub review requests every five minutes, sweeps Notion and delivers answers.

- GitHub: pull request status, checks and review threads come from `gh api graphql`, 50 pull requests to a query, at most every two minutes per open PR. A pull request missing from a batch's answer is read alone; a batch that fails ends that cycle's reads. A pull request GitHub answers 404 for shows `pull request not found on GitHub` on its row and is read again hourly. Reads slow as the account's hourly GraphQL budget falls, so your own tools keep their share: full pace above half left, stretching to every 30 minutes at a tenth, and none below a tenth until the budget resets. Pull requests no active goal tracks drop to every 30 minutes below a quarter, so managers keep their CI and review events longest. Every ym instance reads the same account budget. While reads are slowed, stopped or failing, the board's header says so, with the budget left and when it resets.
- Files: ym watches Claude Code's files through kernel notifications (kqueue on macOS), so an untouched file costs nothing, and rereads a session only when one of its files changes. A board whose inputs (processes, files, database, git, launches, remote hosts) did not change is reused for up to ten seconds, so a change only time causes, like a goal going quiet, shows within ten seconds. The transcript scan cache is `ym-scans.db` beside `ym.db`.
- Opening the board does not start, install or revive a service. `ym service ensure`, `ym serve` and explicit launch commands start background reconciliation; `ym service keep` explicitly installs persistence.
- Ordinary read commands leave a stopped service stopped, even if an old lock file or service installation exists.
- Killing (`K` on the board, `ym kill` on the command line, the same on this host or another, where it runs through that host's ym over ssh):
  - A session: ends its agent with SIGTERM, closes its tmux pane, removes the worktree ym made for it (an adopted session's directory stays) and drops its row. A session ym did not launch only has its agent ended.
  - A goal: the same for its manager, every agent working for it and a running verifier. The goal shows `killed` on the tree for a day, then leaves it as a done goal does; `x` clears it sooner.
  - A chief: retires the chief alone. Its goals and chiefs keep running and report one level up.
  - One y/n names what dies, such as `3 sessions, 3 worktrees, 2 unpushed commits`.
  - Before removing a worktree, ym bundles the commits no remote or default branch holds and any uncommitted or untracked files into `recovery/<key>.bundle` in the state directory of the session's host; nothing is pushed. The launch record keeps the conversation id, prompt, branch and commit. `ym revive <key>` recreates the worktree, puts the work back and resumes the conversation. When the repository is gone and no clone of it is left, revive clones its origin, or starts a new repository, and rebuilds the branch and the work from the bundle; if it cannot, its message names the bundle and the commands that apply it. Killing a session whose worktree is already gone prunes the worktree's registration; `ym revive <goal>` reopens a killed goal (or unretires a chief) and revives every session its kill ended.
  - On the board, counting and teardown run in the background; rows being torn down are marked `x`, and the cursor moves to the next row.
- An exited launch never needs cleaning up by hand. As soon as `ym serve` sees its agent exit, die by a signal, or its pane go, it closes the pane and removes the worktree: a launch that loses nothing lands, and any other has its unpushed commits and uncommitted files bundled into `recovery/<key>.bundle` first. The row leaves the board and the mountains, the landing log records `cleaned up by ym serve; ym revive <key> restores it`, and a goal's feed gets `Exited, cleaned up (recoverable: ym revive <key>)`. Launches already exited when this build first runs are cleaned up on its first sweep. Building the board never runs git. A worktree a process still works in waits until the process leaves. A launch whose pane went while its agent was running, without `ym kill`, and a goal's agent whose pane went, are resumed instead (see Restarts). A session ym only saw running in another terminal stays on the board for a day as `ended outside ym`.
- A launch counts as starting, not gone, for its first two minutes until its tmux session is up, so a fresh agent is never resumed under itself.
- `ym revive` (and `o` on an exited launched session) recreates the worktree and branch when the repository exists, from the branch, else the recorded commit, else the branch on origin, else the default branch. When the launch's own clone is gone it uses another clone of the same repository on this host. When no clone is left it makes a plain directory at the recorded path and resumes the conversation there, without a checkout, and says so.
- A session you run in a terminal, outside ym's server, gets a launch record while the board shows it, so once it ends `ym revive` resumes it on ym's server and it shows as dormant (`ended outside ym`) for a day.
- `ym gc` keeps a landed record past 14 days while its conversation's transcript is still there.
- ym's worktree Git commands and their `wt` children disable automatic Git maintenance and garbage collection. Starting or restoring sessions therefore does not launch detached `git gc`, `prune` or reflog expiry. Explicit repository maintenance remains a separate command; run it under a slot.
- `ym gc` on the default state directory sweeps the repositories of its launches, of sessions it has seen and every repository under `~/dev` with linked worktrees. On any other state directory (`YAMNAYA_STATE_DIR`) it removes only the worktrees and branches its own launches made, so a drill or test never touches your repositories.
- `ym gc` appends a line to `gc.log` in the state directory for every worktree, branch and launch record it removes: the RFC3339 time, what it removed, then `repo=`, `path=`, `branch=`, `head=` (the commit it pointed at) and `reason=`. The file only grows.
- `ym gc`, hourly or not, keeps a worktree holding any git-ignored entry outside the regenerable allowlist, such as a `.env`, and shows it as `ignored files`. Only tool-owned directories like `node_modules`, `.venv` and `__pycache__`, `target` beside a build file git tracks, a `dist` beside a tracked `package.json` whose every file is `*.tsbuildinfo`, a `.claude` holding only Claude Code's `scheduled_tasks.lock`, and a few generated files count as regenerable. `ym gc --dry-run` lists each kept worktree with its reason, and `ym disk` lists those the last real gc or pass kept for what they hold, with their sizes, without walking anything itself.
- `ym kill`, `ym goal close`, `ym serve`'s cleanup and the end of a worker or verifier apply the same rule: they end the pane and bundle uncommitted and unpushed work as usual, but a worktree gc would keep for what it holds, or with a repository among its untracked files, stays where it is, whatever else is in it. The record lands and says so, `ym kill` and `ym goal close` name each worktree that stayed and why, and ignored files are never copied into ym's state. A later `ym gc` removes that worktree once nothing holds it. `ym revive` drops the bundle only when the checkout there shares the worktree's repository and branch and holds everything in the bundle; a clean one at the recorded commit gets the work applied, one that changed since keeps the bundle and says so, and any other checkout makes it refuse without touching anything. Ending and reviving one session take a per-record lock across processes: a second `ym kill` waits and finds the session already ended, `ym serve`'s cleanup skips a record another process holds and retries next pass, and a dead holder releases it. A later end shelves a bundle revive kept in a place of its own, `recovery/shelved/<key>/` and `refs/ym-recovery-shelved/<key>/`, and revive names each shelved bundle until its commits are back in the worktree; it never applies or drops one holding files.
- `ym gc` removes a worktree with submodules using `--force` only when git's own refusal names them and, in that same step, each submodule, recursively, is clean, at the commit its parent records, with every ref, stash and HEAD on a remote, under the parent's rules for ignored files and nested repositories. Otherwise it keeps it.
- `ym disk` says whether the watcher is on. A real serve that cannot read this user's home from the OS logs that and files one owner item.
- `ym serve` reads free space each minute and records one low-disk episode with the affected filesystem. Launch admission holds new work below 10% free. While a filesystem is in a low tier and no automatic pass is due, it files one owner item per episode; with passes on, the item names what the last pass freed and refused and where its log is.
- `ym serve` also runs an automatic pass, on by default, as a detached `ym disk reclaim --auto` at low priority. It starts when no pass has started for `--every` (24h by default), or when a watched filesystem is under `--free` percent free (30% by default), no pass started in the last hour, and free space sits more than 1% of the disk below where the last pass left it. A pass frees only what is provably dead:
  - linked worktrees, never a main checkout, that `git status` shows clean, with every commit on a remote fetched just before, whose HEAD, index and reflog went `--worktree-idle` untouched (1h by default), and that no process, tmux pane, live session at, above, below or nesting it, or goal holds; each is asked again just before its removal;
  - git-ignored cargo `target` dirs and terraform providers unchanged for `--build-idle` (3 days by default) that no process holds;
  - Docker's stopped containers and dangling images created over a day ago, and build cache unused for 2 hours;
  - snapshots of Android virtual devices no emulator runs and no live session names, and such devices whole once unused for 7 days;
  - while a filesystem is still under `--free`, the regenerable caches: Go temp dirs, pnpm, Homebrew, Xcode DerivedData, uv and Go's build cache.
- `ym disk auto` shows the settings, the last pass's summary and the log's path; its flags change them, kept in `disk-auto.json` in the state directory. `--on`/`--off` turn passes on or off, `--free PCT` takes 1 to 95, `--every` at least 1h, `--worktree-idle` at least 1m, `--build-idle` at least 1h. One pass runs at a time, shared with `ym disk reclaim`.
- Each pass appends to `disk-auto.log` in the state directory, one RFC3339-stamped line per event: `pass` with the lowest filesystem's free share and the aim, `freed` and `refused` per thing with its step, path, size as `du` sees it (`apparent_bytes`) and the rule or reason, `skipped` for a step that could not apply, and `done` with the free space the filesystems gained as `statfs` sees it (`freed_statfs`), which clone-backed files make smaller than the apparent total. A refused worktree names the rule it failed: C2 not clean, C3 a commit on no fetched remote, C4 a process or pane in it, C5 a live session or goal naming it. `ym disk` and `ym disk auto` print the last pass's summary.
- A new launch never takes the worktree name of a launch ym still keeps a record of, landed or not, so starting another session with the same slug gets `<slug>-2` and the landed one stays revivable.
- A serve on a state directory other than the default (`YAMNAYA_STATE_DIR`) that sees the directory deleted (its `ym.db` gone, even while `rm -rf` is still removing the rest) ends the tmux server it launched agents on, unless that is ym's default server, and stops. Your default state directory and ym's default tmux server are never torn down this way.
- A Claude session ym launched that sits at the folder trust dialog in its first ten minutes is trusted again and restarted, since another session's config save can drop the trust ym recorded.

**Restarts.** `ym service keep` keeps `ym serve` running across logouts and reboots. On macOS it writes and loads a LaunchAgent (`~/Library/LaunchAgents/io.yamnaya.ym-serve.plist` for the default state directory, `io.yamnaya.ym-serve-<hash>.plist` for any other) that starts it at login and again whenever it exits, in the login shell's environment, logging to `work-service.log` in the state directory. Each line `ym serve` writes there starts with its RFC3339 time; past 1 MiB the log moves to `work-service.log.1`, replacing the previous one, so the two never grow past about 2 MiB. On Linux it writes a systemd user timer (`ym-serve.timer`, or a name of its own for another state directory). The board and `ym install` set it up for the default state directory when they run as the `ym` on your `PATH`, so you never run it. `ym service unkeep` removes it; `ym service status` shows `kept` and `kept_pid` when loaded.

None of this needs `sudo`. When the board or a command warns that launchd does not keep `ym serve`, run `ym service keep` as yourself (or press `Y` on the board and `enter` on the keep row); if it fails again, run `launchctl bootout gui/$(id -u)/io.yamnaya.ym-serve` and then `ym service keep`.

**Repairing this host.** `ym repair` (`r` under `Y`, each check shown as it ends) finds root-owned files in `~/.local/state/yamnaya` and `~/.local/state/agent-slot`, and ym processes running as root: a root `ym`, a root `tmux -L ym` server and every agent under them. It never runs sudo: it prints the one `sudo kill <pids>` and `sudo chown -R` that fix them, and why they are dangerous. It fixes the rest itself: a launchd agent that is not loaded or runs another binary is rewritten and reloaded, a `ym serve` for this state directory that launchd did not start is stopped so launchd's takes over, tmux and ssh sockets nothing listens on are removed, relays to hosts nothing carries to are dropped, and typing locks of panes that are gone are removed. A relay a host keeps refusing is only named, with the `ym relay drop` that stops it. While root-owned files or root ym processes exist, the board's header says so with `· Y r to repair`. Launchd checks run only from the `ym` on your `PATH` on macOS.

**Never run ym as root.** `ym` run as root for another user (as `sudo ym` does), or as a user whose state directory another user owns, exits 1 before it touches any state and prints the fix. A root `ym` would write root-owned files into your state, which your own `ym` and `ym serve` then cannot update. When your `ym` finds files in its state directory or in `~/.local/state/agent-slot` that another user owns, the board opens with a warning naming them, and a command that fails on one prints the same fix: `sudo chown -R <you>:<group> ~/.local/state/yamnaya ~/.local/state/agent-slot`.

After a restart:

- A manager or chief resumes in its own session and conversation, told it stopped and what it missed. If its transcript is gone, it starts over from its prompt and brief, under the same id on Claude and under the new thread Codex records on Codex. `ym goal relaunch` still starts a fresh session.
- Every session ym launched whose agent was running when its pane went, without `ym kill`, resumes in its own conversation instead of landing, whether or not it works for a goal. A goal's manager gets a `resumed` or `resume-failed` event, and `resume-failed` shows in your feed. `ym kill` keeps an agent stopped. A session whose transcript holds no turn starts over on its first prompt.
- Sessions you had running in terminals outside ym's server when the host went down resume on ym's server in their own directories and conversations. `ym serve` keeps the list in `alive.json` in the state directory.
- The default state directory's `ym serve` unloads and removes any other `io.yamnaya.ym-serve-*` LaunchAgent whose ym binary or state directory is gone, as a rehearsal in a deleted scratch directory leaves, so launchd stops retrying it at login.
- Resumes go one at a time, at most one every 10 seconds. Once every launched session found gone has come back or failed, one desktop notification says what resumed, what started over and what could not.

    ym service status     heartbeat and last error
    ym service restart    restart it with this shell's environment
    ym service keep       keep it running across reboots (unkeep undoes it)
    ym serve --wait       wait for a running serve to exit, then take over

Agent questions, manager answers and other automated instructions are durable supervisor actions. ym checks that current facts still require action and waits for the recipient to be idle before using native harness control; it never falls back to terminal pasting. `ym action list` shows pending, blocked and uncertain actions; inspect an uncertain submission before explicitly retrying it. Owner-authored messages and owner answers use the owner delivery path. `ym item inbox` labels owner messages, system tool results and legacy content with unknown sources; system and legacy messages never auto-type or resume a session.

YM-owned agents receive a short routing notice at launch and with resumed work. Public replies queue at most one reminder, read through `ym item inbox` or included with an already-needed supervisor action. A reminder never wakes a model by itself; off and unowned sessions are excluded.

**Notion.** Create an internal integration at notion.so/profile/integrations with read content, read comments and read user information including email, share your pages with it, then press `Y` on the board, `enter` on the Notion row, and type your Notion email and the token (or run `ym docs connect <your Notion email>` and paste it). ym sweeps pages edited in the last 21 days, and every 15 minutes rereads the comments of each of those pages tied to you, edited since or not, and of every page with an ask open, so a new comment, reply or resolution is found even if Notion leaves the page's edit time alone; a page is read in full again only when its edit time or its comments change. A page is tied to you when you created it, wrote in or are mentioned in one of its threads, or it lists you in a reviewer, approver or sign-off people property. A discussion addressed to you becomes an ask; one about a goal's work goes to that goal's manager instead, as one durable document action listing its new or changed threads. Each document is one queue row however many threads it has open (`enter` opens the page, or the thread when there is only one; the open row lists each thread with its link); each thread closes on its own when it is resolved or answered, or once the comment asking you is more than 21 days old. A row you clear stays hidden as its threads close and comes back when any of them gets a new comment. `ym docs` shows the last sweep and where each ask went.

**Limits.** Claude Code reports limits only to its statusline. `ym install --statusline` wires it; by hand, add `printf '%s' "$input" | ym limits record >/dev/null 2>&1 &` to your statusline command.

## Commands

| Group | Command | Does |
| --- | --- | --- |
| Board | `ym` | the board |
| | `ym theme [name]` | list the board's themes with the current one starred, or switch to one |
| | `ym sessions [--local] [--json]` | every live session on this host and remembered hosts |
| | `ym waiting [--json]` | idle sessions whose last reply asks you |
| | `ym board` | this host's latest snapshot as JSON, for another host's ym; `--build` builds it now; another host's ym passes `--since` to get only what changed |
| Goals | `ym goal [--codex] [--repo P] "<ask>"` | start a goal and its manager, on codex with `--codex`, whose verifiers run on the same harness; the ask is one quoted argument, so a subcommand this binary lacks is refused instead of becoming a goal |
| | `ym goal list [--under CHIEF] [--json]` | the goal tree with states and briefs, and under each goal every agent still working for it, sessions its manager started and Claude subagents inside the manager or those sessions: busy, waiting, onboarding, idle or adrift, its latest tool call, reply or question, its branch's commits and its PRs; the count says how many more finished |
| | `ym goal show <id>` / `feed <id>` | one goal with its verifications / its event feed |
| | `ym goal send [--subtree] <id>[,<id>] <text>` | message managers or chiefs |
| | `ym goal steer [--file F\|-] <id>` / `context [--all] <id>` | change what a goal or chief is about / print its plan revisions |
| | `ym goal relaunch <id>` / `drop <id>` | fresh session from prompt and brief / stop supervising |
| | `ym goal ack <goal>` | clear a stuck goal from your queue, or a done goal from the goal tree |
| | `ym goal close <goal> --as finished\|superseded\|abandoned --why <reason> [--override-verifier]` | end a goal with a recorded reason, as a chief above it or the owner; `ym revive <goal>` reopens it |
| | `ym goal list --archived [--json]` | every ended goal with its disposition, reason, actor and age |
| | `ym goal authority [<repo> --merge\|--no-merge]` | where managers may merge |
| | `ym chief [--codex] [--over ID,ID] [--remit T] "<name>"` | start a chief, on codex with `--codex`; `attach <child> <chief>`, `detach <child>` |
| Manager | `ym goal update "<line>"` | post where the goal stands |
| | `ym goal wake <when> <why>` | wake me at `30m`, `2h`, `15:04` |
| | `ym goal event <n>...` | print events a wake lists, whole |
| | `ym goal pr drop <goal> <pr-url> --why "<line>"` | untie a pull request the goal does not own, so verification never waits on it (the manager or the owner) |
| | `ym goal resume --source ID --reason TEXT` | register authorized direct-chat work and withdraw completion |
| | `ym goal assign <worker> [--planned] --source ID --reason TEXT` | register an assignment before work starts |
| | `ym goal bind <assignment> <worker-session>` | bind a planned assignment to its worker |
| | `ym goal assignments [goal]` | list assignment generations and terminal reports |
| | `ym goal report <assignment> --summary TEXT` | submit a terminal result for manager acceptance |
| | `ym goal accept <assignment> --report EVENT` | accept that assignment generation's terminal report |
| | `ym goal done --summary "<line>" [--evidence "<line>"]...` | hand the goal to verification |
| | `ym goal brief --assessment A --changed C --uncertainty U --next N --waiting-on W` | record the next brief version |
| | `ym goal adopt [<id>] --revision N` | record taking a steered revision on |
| | `ym goal artifact <url>` | register a richer brief |
| | `ym goal verdict <goal> --pass\|--fail [--finding "<line>"]...` | (verifier) record the verdict, only from inside the verifier session; `--session` is refused |
| Items | `ym item add --kind decision\|default\|chore\|go --question "..." [--rec "..."] [--option "label=effect"]... [--evidence <link>]... [--tried "..."]` | ask your manager, or the owner when you have none; ym attaches the evidence it can find |
| | `ym item list [--all] [--everywhere] [--to-me]` | open items; `--to-me` is what is routed to the calling manager |
| | `ym item show\|answer\|dismiss\|snooze\|reopen\|go <id>` | act on one item |
| | `ym item prepare <id> [--rec "..."] [--option "label=effect"]... [--evidence <link>]... [--tried "..."] [--assumption "..."]` | (manager) add what an open ask lacks; `--option` replaces its options, `--evidence` appends; refused if an owner-bound ask would still not be ready |
| | `ym item inbox` | answers and messages the calling session has not received |
| | `ym off [<session\|goal\|chief>]` / `ym on [...]` | stop ym for the calling session, or the one named / start it again, handing over what waited in one message |
| | `ym throttle [<session\|goal\|chief>]` / `ym unthrottle [...]` | pause every ym agent and everything it runs (SIGSTOP), or those named / resume them (SIGCONT) |
| Sessions | `ym new [--codex] [--repo P] [--slug S] "<prompt>"` | start an agent in a new worktree on ym's tmux server |
| | `ym open <session\|item>` / `ym send <session> <text>` | go to a session / send it a follow-up |
| | `ym adopt <session>` | move a session from another terminal onto ym's server |
| | `ym kill <session\|goal\|chief> [--yes]` | end it completely, as `K` does; see Killing |
| | `ym launched [--landed]` / `ym revive <key\|goal>` | what ym started / resume an exited or killed one, or a killed goal |
| | `ym slot [--nice N] -- <command>` / `ym slot --status [--json]` | run a heavy command in a shared machine slot / who holds and waits for them |
| | `ym gc [--dry-run]` | remove idle clean worktrees and merged branches |
| | `ym disk` | show free space on the filesystems ym watches, their tier and any low-disk item |
| | `ym disk reclaim [--tier N] [--dry-run]` | run one reclaim pass now at low priority; `--tier` forces a tier past the 25% target |
| | `ym disk auto [--on\|--off] [--free PCT] [--every D] [--worktree-idle D] [--build-idle D]` | show or set `ym serve`'s automatic pass, which frees only what is provably dead |
| | `ym switch <session> --to claude\|codex [--relaunch]` | port a session to the other harness |
| | `ym switch [<session\|goal\|chief>,...] [--from LOGIN] [--host H] [--goal ID] [--profile ID] [--to claude\|codex]` | move many sessions to another login or harness at once |
| Usage | `ym usage [--top N]` / `ym limits` / `ym health` | spend, limit windows, weekly item health |
| Drift | `ym health drift [--since D] [file...]` | replay this machine's transcripts and list each time an agent was busy going nowhere |
| Hosts | `ym remote install <host>` / `ym remote <host> [args]` / `ym remote rename <host> [nickname]` / `ym remote forget <host>` | see Remote hosts |
| | `ym relay [drop <seq>]` | what this host still has to carry, or stop carrying a refused one; also where the owner sits and each host's ym build |
| | `ym owner-host [host\|self\|none]` | show or set the host the owner sits at, the only one that raises the owner's notifications |
| | `ym remote repair <host>` / `ym repair` | check and fix the way to a host / ym on this host, ending in one line saying what to do |
| Setup | `ym install [--statusline]` / `ym update [branch-or-commit]` | link the skill / build and install ym from its repository's default branch, or the given branch or commit; a running board restarts into it |
| | `ym service status\|restart\|keep\|unkeep` / `ym docs [connect <email>]` | background service / Notion |
| | `ym profiles [add\|login\|default\|remove]` | login profiles; see Login profiles |

### Everything from the board

You never need these commands by hand: `ym` opens the board, and every one of them is a key there. The CLI stays for agents and scripts. Agent-facing commands (`ym item add`, `ym item inbox`, `ym item prepare`, `ym new` from an agent, `ym goal brief`, `update`, `wake`, `event`, `done`, `adopt`, `artifact`, `verdict`, `ym slot`, `ym serve`, `ym board`) are not listed.

| Command | Board |
| --- | --- |
| `ym goal`, `ym new`, `ym chief` | `n` / `N`, `+`, `c n` or `C` |
| `ym sessions`, `ym waiting`, `ym goal list`, `ym goal feed`, `ym goal context` | the board itself; `enter` opens a row |
| `ym open` | `o` / `O` |
| `ym adopt` | `M` |
| `ym send`, `ym goal send` | `s`, or `r` on a goal, chief or session |
| `ym item answer`, `go`, `dismiss`, `snooze`, `reopen`, `show`, `list` | `r`, `g`, `x`, `l`, `u`, `enter`, `I` |
| `ym goal show` | `b`, `W` |
| `ym goal steer` / `relaunch` / `ack` / `pr drop` | `S` / `R` / `x` / `X` |
| `ym chief attach`, `ym chief detach` | `c a`, `c d` |
| `ym kill` | `K` |
| `ym goal close` | `d` |
| `ym off`, `ym on` | `z` |
| `ym switch --to` / `--profile` | `T` / `B` on the session |
| `ym switch --from` / many sessions | `space` marks, then `@` |
| `ym profiles`, `add`, `login`, `default`, `remove` | `B` |
| `ym launched`, `ym revive` | `E`; `enter` on an exited row also revives |
| `ym remote <host>`, `ym remote install`, `ym remote rename`, `ym remote forget`, `ym remote repair`, `ym relay`, `ym relay drop`, `ym owner-host` | `H` |
| `ym service status`, `restart`, `keep`, `unkeep`, `ym docs`, `ym docs connect`, `ym goal authority`, `ym update`, `ym repair` | `Y` |
| `ym usage`, `ym limits` | `U` |
| `ym health`, `ym health drift`, `ym slot --status` | `h` |
| `ym gc` | `G` |
| `ym phase`, `ym vibe`, `ym project rename`, `merge`, `split` | `p` `P`, `v`, `e`, `m`, `S` |

A command a screen runs is the same `ym` command, run off the board: its row says what is running (`installing ym on box… 41s`), then how it ended. A token typed on the board, such as Notion's, shows as dots and reaches `ym docs connect` on its standard input, never its arguments.

Session commands accept a full session ID, the shorthand printed by `ym sessions`, or an unambiguous prefix of at least six characters. UUIDv7 sessions, including Codex threads, display the last 12 characters so sessions started together have distinct labels; Claude UUIDv4 sessions display the first eight. An ambiguous shorthand or prefix returns an error with the full IDs instead of selecting a session. Stored sessions, inboxes, goal links and adopted launch keys use full IDs.

Commands that act for an agent use Codex's full `CODEX_THREAD_ID` in its tool shells, including when the shell's process ancestry names no session or a different one. Otherwise they find the session by walking up the process tree to the nearest `claude` or `codex` process; `--session` overrides. State lives in `~/.local/state/yamnaya/ym.db` (`YAMNAYA_STATE_DIR` overrides).

Owner-authored messages on ym's tmux server are recorded before a paste starts. ym checks the composer before Enter and checks that it clears afterward. If the paste or submission cannot be confirmed, the session's message list shows "submission uncertain (not replayed)". ym never pastes that message again. Open the session with `ym open <session>` to inspect its composer and conversation before deciding whether the remaining draft needs submission; the message list keeps the original text for comparison. An owner message for which no paste started stays pending for `ym item inbox` or delivery when the input box becomes available. Only recorded owner messages from the last hour are typed automatically, at an empty, idle prompt; Codex's Working indicator keeps a busy pane out of that path. Automated actions use native harness control, and system or legacy messages remain readable through the inbox without terminal replay.

ym starts Codex as the platform binary its npm package ships rather than through its node wrapper, since endpoint security such as SentinelOne kills a node process whose command line carries a long prompt, as every manager's does. `YAMNAYA_STATE_DIR`, `YAMNAYA_YM_SOCKET` and `YAMNAYA_NO_SERVE` reach Codex's shells, so `ym` run there acts on the same state and tmux server.

## Login profiles

ym keeps the existing default Claude and Codex login. `B` on the board lists every Claude and Codex login on this host and every remembered host, each with its account, its limit windows and when they reset, its root, and which one launches use when none is named:

- `a` adds one on the selected conversation's host and harness: type its label, with `tab` switching between claude and codex and `ctrl+t` picking the host, then accept or edit its root, `~/.claude-<label>` or `~/.codex-<label>` on that host. Registration starts native login and returns with the new profile selected. If registration fails, edit the root and retry, or `esc` then `a` to change the label; `i` retries authentication.
- `i` logs in: the native login runs in this terminal and the board comes back when it ends. On another host it runs there over ssh, Codex with device authorization, so the link and the one-time code show as Codex prints them; open the link in any browser.
- `d` makes it the launch default for its harness on its host, `x` removes it (its root and the login in it stay on disk).
- Opened with `B` on a session, goal or chief row, or a stopped launch in `E`, the cursor starts on its current login. After authentication, `enter` switches only that conversation to the selected login, or to the first row's auto, a different verified login. Switching applies at once to idle or stopped conversations and verified native quota stops; on a busy conversation it stays queued, shown on its row, until the conversation itself ends its turn, whatever background work it has running. The resumed conversation reads a note with the old and new login, the reason, and the background tasks that ended with the switch. Switching back to the current login cancels a queued switch, and switching to another replaces it. Adding and logging in leave launch defaults unchanged. A manager's or chief's saved profile follows the switch; existing child sessions keep their profiles.

From a shell: `ym profiles add claude personal --label Personal --root ~/.claude-personal` (the root is absolute or under `~/` on that host), `ym profiles login <harness> <id>`, `ym profiles default <harness> [<id>]` and `ym profiles remove <harness> <id>`; on another host, `ym remote <host> profiles login codex personal --device-auth`. Native provider storage keeps each profile's credentials separate.

Use `--profile <id>` with `ym new`, `ym goal`, and `ym chief`. The board cycles launch profiles with Shift-Tab. Unspecified launches inherit a usable parent profile or choose deterministically among profiles without a known exhausted pool, trying the launch default first. Profile and subscription identity are separate: aliases of the same provider principal/workspace share quota; missing identity or quota is shown as unknown.

`ym switch <session-or-launch> --profile <id>` resumes a conversation using another login: at once when it is idle, exited or at a verified quota stop, otherwise when it ends its turn; background subagents and shells end with the switch and the resume note lists them. A queued switch shows on the session's row, with its blocker if one stops it, and `ym revive` applies one left on an exited session, while killing or landing the session closes it. `--profile auto` chooses a different verified pool. Background failover waits for a structured subscription exhaustion plus the session's own turn end, records attempted pools, and resumes with an instruction to inspect prior tool effects before continuing. It does not replay the previous prompt. Exactly-once tool execution cannot be guaranteed by a native resume.

Several sessions, or `--from`, `--host` or `--goal`, switch every match at once, on this host and every host ym remote reaches. `--from` takes a login id, label or account and matches every login of that account, so `--from claude/default` also catches a pooled login of the same account. Each session moves to its own host's login of the `--profile` account, or, with no `--profile`, to the account of `--to`'s harness (else its own) with the most quota left in `ym limits`, never the one it is on. ym lists every move and asks y/n; `--dry-run` only lists, `--yes` skips the question, and each session's outcome prints after. On the board, `space` marks sessions or goals and `@` does the same for them, or, with nothing marked, for every agent `!` would reach.

Managed Codex sessions own a private native app-server and remote TUI connection, with an explicit supervisor tool-output transport. Native session identity is isolated from the session that launched it. An uncertain startup receipt leaves the server and TUI alive; it is not treated as a confirmed rejection.

An explicitly empty or relative default `CLAUDE_CONFIG_DIR` is unsupported because native Claude resolves its storage against the working directory. Choose a named absolute profile, or intentionally unset that variable or configure an absolute default. Absolute legacy root spelling and the default secure-storage override stay intact; other profiles and providers remain available.

`ym usage`, `ym limits`, and the board separate profile usage and subscription windows. Copied history keeps its original payer; only new destination responses and fresh limit observations belong to the destination. Account changes in an existing root create accounting epochs rather than relabeling older charges. Remote snapshots preserve host scope and deduplicate account-global quota observations; older snapshots report usage unknown.

## MCP connections

Press `F` on a session to inspect its exact host, login, native root and working directory. From settings (`Y`), choose **MCP connections**, or press `m` on a login in `B`. Without a selected session, choose a host/login and its working directory. An older host that does not report a session's native root must be updated before that session can manage connections. Offline hosts never fall back to this machine.

Inventory reads configuration files without starting servers. Each definition shows its scope and source, whether another file definition shadows it, approval, authentication and the last explicit health result. A configured server has unknown authentication and unchecked health until checked. Plugin, cloud and managed sources are explicitly unenumerated; `o` hands your terminal to the native harness, where `/mcp` provides their inventory and project approvals.

- `n` connects the Notion HTTP preset; `a` adds a custom HTTP or stdio server, or SSE with Claude. Claude asks for user, project or local scope, with user selected initially. Codex's native MCP CLI supports user scope; project entries are visible and read-only here. The confirmation shows the full destination before adding.
- `i` runs native OAuth login in your terminal. Another host uses `--no-browser`, showing its authorization link and accepting its callback there. ym does not save those terminal streams. `l` logs out.
- `c` checks the selected effective server explicitly. It may launch that server. Authentication and connectivity are separate; a cached catalog or definition does not establish an active connection. `r` rereads files only.
- `x` removes the exact selected source/scope. Another login's servers and credentials are never copied. Existing sessions may need native reconnect or resume after a change.

The CLI uses the same targets and operations:

```sh
ym mcp list --harness claude --profile personal --cwd /path/to/repository
ym mcp add notion --notion --harness claude --profile personal --scope user --cwd /path/to/repository
ym mcp login notion --harness claude --profile personal --scope user --cwd /path/to/repository
ym mcp check notion --harness claude --profile personal --scope user --cwd /path/to/repository
ym remote workstation mcp list --harness codex --profile default --cwd /home/user/repository
```

`--root`, `--source` and `--revision` bind operations to an inspected target and definition; the TUI supplies them. `ym mcp list` without a harness lists this host's configured logins; an explicit profile requires a harness. `ym mcp manage` opens the selected native harness for advanced configuration without collecting credentials in ym.

Native command contracts were inspected on Claude 2.1.296 and Codex 0.162.1. Claude `mcp get` checks approved definitions and reports pending project approval without connecting. Both support `mcp login --no-browser`; logout receives no such flag. Codex checks use `mcpServerStatus/list` with `serverName` and `toolsAndAuthOnly`, parsing `authStatus` separately from `runtimeStatus`; missing runtime status remains unknown or initialized, not connected. Unsupported native versions report unavailable status.

**Notion discussion inbox (ym docs)** is separate. Its integration token connects the background discussion sweeper and does not grant agents Notion tools.

## Development

    ym slot --lane yamnaya-test -- nice -n 19 go test -p 2 ./internal/<package>/...
    ym slot -- go vet ./...
    staticcheck ./...

`internal/core` holds goals, managers, chiefs, routing, the supervisor, events and verification, and imports no adapter. `internal/harness/claude` and `internal/harness/codex` read each CLI's own files; `internal/host/tmux` runs ym's tmux server; `internal/launch` creates and lands worktrees; `internal/scene` holds the theme-independent scene model, the canvas and the theme registry; each theme is a package under it, `internal/scene/mountains` the default (`internal/scene/THEMES.md` says how to add one).

`tools/rehearse/rehearse.sh [--host H | --local] [--scenario S] [--ask TEXT] [--ref REF] [--timeout MIN] [--model ID]` runs a real goal end to end against a private proving-ground repository (`$YM_REHEARSAL_REPO`, else a new one per run) with its own state directory and tmux server, logging every change to `timeline.log`. Scenarios inject one fault: `clean`, `kill-manager`, `kill-worker`, `freeze-worker`, `break-ci`, `review-comment`, `kill-serve`. A rehearsal runs on a remote host over ssh so it puts no load on your Mac: `--host H`, else `$YM_REHEARSAL_HOST`, else the one host `ym remote` has reached. It runs on this machine only with `--local`. On the remote host the script runs from a yamnaya clone it keeps in the rehearsal root. Every run lives under `~/tmp/arbiter-work/yamnaya-rehearsal/<stamp>-<scenario>` on the host it runs on, and that root holds a `.ym-rehearsal` file: a ym whose state directory is outside a marked root never shows, records or adopts a session working under it, so your own ym ignores rehearsals while the rehearsal's ym runs them. Every Claude session a rehearsal launches (manager, chief, workers, verifier) runs on `claude-haiku-5-5`; `--model ID` picks another, such as an Opus id, for a run that needs one. Codex sessions run on `gpt-6-luna`. The run's ym reads these from `YAMNAYA_CLAUDE_MODEL` and `YAMNAYA_CODEX_MODEL`, which pass `--model` to every session it starts or resumes (a session record's own model wins on resume); unset, as in every real goal, sessions keep the harness default. Codex runs with `CODEX_HOME` in the run directory, holding copies of your Codex login and config, so its threads stay out of `~/.codex`. Claude runs on your own `~/.claude`, since a separate config directory would leave it logged out.

A drill by hand, such as running a scratch build of ym, keeps out of your own ym this way:

1. Make a drill root and mark it: `mkdir -p ~/tmp/arbiter-work/drill && touch ~/tmp/arbiter-work/drill/.ym-rehearsal`. Keep the drill's repositories, worktrees and state under it.
2. Export `YAMNAYA_STATE_DIR=<root>/state`, `YAMNAYA_YM_SOCKET=<name>` and `YAMNAYA_TMUX_SOCKET=<name>` (private tmux server names), plus `HOME`, `CLAUDE_CONFIG_DIR` and `CODEX_HOME` under the root for any claude or codex it starts. A `--chrome` start writes the browser's native-host manifests under `HOME` and points them into `CLAUDE_CONFIG_DIR`, so a real `HOME` is left pointing into the root you remove. `CLAUDE_SECURESTORAGE_CONFIG_DIR` at a real config root keeps that root's login.
3. When done, run `tmux -L <name> kill-server` for both names and remove the root.

A scratch build run without `YAMNAYA_STATE_DIR` acts on your own state directory. It still never takes over your `ym serve`: only the `ym` on your `PATH` writes the default state directory's LaunchAgent, so a build run by its path cannot point launchd at itself.

Every Go test package's `TestMain` calls `agenttest.Run`, which runs the tests inside a fresh marked root, with `HOME`, `TMPDIR`, `CLAUDE_CONFIG_DIR` and `CODEX_HOME` under it, `YAMNAYA_STATE_DIR` at the default state directory under that `HOME`, and private `YAMNAYA_YM_SOCKET` and `YAMNAYA_TMUX_SOCKET` servers that it ends afterwards. Your ym never shows or adopts a session a test starts. A test that signals a process it did not start and that works outside the root has the signal refused, and the package fails. ym never adopts a session working in your home directory.

Drills work in scratch directories even when nobody marks them, so a ym treats `/tmp`, the system temporary directories (`/var/folders` on macOS) and `~/tmp/arbiter-work` as rehearsal roots too: it never shows, records or adopts a session working under one of them unless its own state directory is under the same one. The nearest root wins, so a marked root inside a scratch directory decides for the sessions under it. A ym on any state directory other than the default keeps to the nearest root holding its state directory: it shows, records, adopts and acts on only the sessions working under that root or in a worktree one of its own launches made, so a drill's `ym serve` never touches your real sessions. A drill whose state directory has no root around it sees only its own launches.

If a request was mistakenly refiled under a chief, select the copy in `I` and press `J`, then enter the original item and reason. From a shell, `ym item consolidate <copy> <original> --why "<reason>"` combines its preparation and evidence into the original, reopens it for the owner, and dismisses the copy with a link to the original. Both histories remain. Use this only to correct an identified duplicate; routine escalation uses `ym item escalate`.

### Supervisor control

Supervisor follow-ups are durable actions, separate from messages written by the human owner. Codex sessions launched or resumed by Yamnaya use a private native app-server connection and tool output; automated delivery never types into a terminal. Actions keep the same identity when carried to another machine, and receipts return to their origin. An uncertain submission requires acknowledgement or explicit recovery rather than automatic resubmission.

Managed Claude sessions keep the native interactive client and its subscription authentication. Supervisor actions use Claude Code's [native peer inbox](https://code.claude.com/docs/en/cross-session-messaging#the-sessions-inbox-socket), with the sender named `YM`; they do not attest the owner's permission mode or authenticate as a child of the receiving session. Yamnaya scopes `crossSessionInbound` to each managed launch through `--settings`, preserving existing settings and explicit inbound policies. Managed policy and stricter project/local policy still apply. Initial launch tasks retain their normal native prompt semantics, and recovery notes remain durable actions rather than positional prompts. Native held, refused and dropped receipts remain visible; a held action may later be released. A socket write, clean close or delivery receipt does not prove the agent accepted or acted: the action remains uncertain until the receiving session records `ym action accept` or `ym action complete`. Uncertain or held actions are not automatically resent. There is no terminal fallback or channel/plugin requirement.
