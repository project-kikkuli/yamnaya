#!/usr/bin/env python3
"""cs — find and pick up coding-agent sessions (Claude Code + Codex), even after the transcript is gone.

    cs [query]                     fzf picker over every session, newest first
    cs pickup  <id> [claude|codex|opencode|gemini] pick up in that tool (default: its own)
    cs resume  <id>                same as `pickup <id>` in its own tool
    cs restore <id>                bring a purged transcript back from an Entire checkpoint
    cs port    <id> --to claude|codex  rebuild in the other tool without launching; prints the new id
    cs attach  <id> [--branch B]   write an Entire checkpoint for the session straight to the
                                   checkpoint remote (never amends a commit, never touches main)
    cs --refresh                   (re)index Entire checkpoint remotes found in your projects
    cs --index                     print the row index as TSV
    cs --preview TOOL ID           preview pane (used by fzf)

Picker keys
    Enter   pick up in the session's own tool
    Ctrl-A  pick up with Claude Code        Ctrl-O  pick up with Codex
    Ctrl-P  pick up with OpenCode           Ctrl-G  pick up with Gemini
    Ctrl-E  checkpoint to Entire (after the fact)               Ctrl-Y  copy id

What "pick up" uses, best source first
    1. the transcript on disk                       -> exact resume (same tool) or a compact port
    2. an Entire checkpoint (raw transcript)        -> restored verbatim, then as above
    3. a copy Codex imported earlier (text only)    -> compact rebuild
    4. your prompts from history (no replies kept)  -> prompt-only rebuild

A rebuild/port carries your prompts and the assistant's text replies inline. Tool calls
and results go to a markdown sidecar (~/.cache/cs/activity/<tool>-<id>.md) that the
opening banner points the model at, so they cost no context until needed. Long sessions
keep the opening turns and the most recent ones inline, with a marker for what was cut.
Rebuilt sessions for the same tool keep the original session id.
OpenCode and Gemini start interactive sessions with the conversation as their initial prompt.
All launches bypass permission prompts. OpenCode uses its build agent with allow permissions.

Sources
  Claude Code  ~/.claude/history.jsonl + ~/.claude/projects/<dir>/<id>.jsonl
  Codex        ~/.codex/state_5.sqlite threads + ~/.codex/history.jsonl + rollout files
  Entire       a project's .entire/settings.json names a checkpoint repo; its checkpoints
               branch carries raw transcripts (a session Claude Code purged under
               cleanupPeriodDays, default 30, comes back verbatim).

Status column: local · entire (restorable) · codex-copy (Codex holds a copy) · prompts-only

Attach builds the checkpoint in Entire's own layout (metadata, full + compact transcript,
prompt, content hash) and pushes one commit to the project's checkpoint remote from a
throwaway clone. Nothing in the project repo changes; the `Entire-Checkpoint:` trailer is
printed for the next commit you make on that branch. It also makes the session restorable.

Requires: fzf, python3, git; the selected harness (claude, codex, opencode, or gemini).
"""
import hashlib
import json
import os
import re
import secrets
import shutil
import signal
import sqlite3
import subprocess
import sys
import time
import uuid
from datetime import datetime, timezone

CLAUDE = os.path.expanduser("~/.claude")
CODEX = os.path.expanduser("~/.codex")
CACHE = os.path.expanduser("~/.cache/cs")
ENTIRE_BRANCH = os.environ.get("CS_ENTIRE_BRANCH", "entire/checkpoints/v1")
ENTIRE_MAX_AGE_S = 12 * 3600
BLOB_CAP = 4000          # chars of joined prompts per fzf row
USER_CAP = 6000          # chars kept per user prompt in a rebuild
ASSISTANT_CAP = 3000     # chars kept per assistant reply in a rebuild
TOTAL_CAP = int(os.environ.get("CS_TOTAL_CAP", 60000))  # chars per rebuilt session
HEAD_TURNS = 4           # opening turns always kept when trimming


# ---------------------------------------------------------------- helpers

def uuid7() -> str:
    ms = int(time.time() * 1000)
    n = (ms << 80) | (0x7 << 76) | (secrets.randbits(12) << 64) | (0b10 << 62) | secrets.randbits(62)
    return str(uuid.UUID(int=n))


def iso(ts_ms: int) -> str:
    return datetime.fromtimestamp(ts_ms / 1000, tz=timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.") + f"{ts_ms % 1000:03d}Z"


def parse_iso(s: str) -> int:
    try:
        return int(datetime.fromisoformat(s.replace("Z", "+00:00")).timestamp() * 1000)
    except Exception:
        return int(time.time() * 1000)


def tool_version(cmd: str) -> str:
    try:
        out = subprocess.run([cmd, "--version"], capture_output=True, text=True, timeout=10).stdout
    except Exception:
        return "0.0.0"
    m = re.search(r"(\d+\.\d+\.\d+)", out)
    return m.group(1) if m else "0.0.0"


def claude_project_dir(project: str) -> str:
    # Claude Code names the project directory by replacing every non-alphanumeric
    # character of the absolute path with '-'.
    return os.path.join(CLAUDE, "projects", re.sub(r"[^A-Za-z0-9]", "-", project))


def die(msg: str, code: int = 1):
    print(msg, file=sys.stderr)
    sys.exit(code)


def note(msg: str):
    print(f"cs: {msg}", file=sys.stderr)


class Session:
    __slots__ = ("tool", "id", "project", "last", "prompts", "transcript", "status", "entire", "codex_copy", "branch")

    def __init__(self, tool, id, project, last, prompts, transcript):
        self.tool, self.id, self.project, self.last, self.prompts, self.transcript = tool, id, project, last, prompts, transcript
        self.status, self.entire, self.codex_copy, self.branch = "local", None, None, None

    def has_transcript(self) -> bool:
        return bool(self.transcript) and os.path.isfile(self.transcript)


# ---------------------------------------------------------------- sources

def load_claude() -> dict:
    path = os.path.join(CLAUDE, "history.jsonl")
    sessions = {}
    if not os.path.isfile(path):
        return sessions
    with open(path, "rb") as f:
        for line in f:
            try:
                h = json.loads(line)
            except ValueError:
                continue
            sid = h.get("sessionId")
            if not sid:
                continue
            text = (h.get("display") or "").replace("\n", " ").replace("\t", " ")
            ts = h.get("timestamp") or 0
            s = sessions.get(sid)
            if s is None:
                project = h.get("project") or ""
                sessions[sid] = Session("claude", sid, project, ts, [(ts, text)],
                                        os.path.join(claude_project_dir(project), f"{sid}.jsonl"))
            else:
                s.prompts.append((ts, text))
                s.last = max(s.last, ts)
    return sessions


def load_codex() -> dict:
    sessions = {}
    db_path = os.path.join(CODEX, "state_5.sqlite")
    if not os.path.isfile(db_path):
        return sessions
    prompts = {}
    hist = os.path.join(CODEX, "history.jsonl")
    if os.path.isfile(hist):
        with open(hist, "rb") as f:
            for line in f:
                try:
                    h = json.loads(line)
                except ValueError:
                    continue
                sid = h.get("session_id")
                if sid:
                    prompts.setdefault(sid, []).append(((h.get("ts") or 0) * 1000, (h.get("text") or "").replace("\n", " ").replace("\t", " ")))
    db = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True, timeout=5)
    rows = db.execute("select id, cwd, rollout_path, coalesce(updated_at_ms, updated_at*1000), first_user_message, "
                      "coalesce(thread_source,''), archived, git_branch from threads").fetchall()
    db.close()
    for sid, cwd, rollout, last, first, source, archived, branch in rows:
        if source == "subagent" or archived:
            continue
        ps = sorted(prompts.get(sid) or [])
        if not ps and first:
            ps = [(last or 0, first.replace("\n", " "))]
        s = Session("codex", sid, cwd or "", last or 0, ps, rollout or "")
        s.branch = branch
        sessions[sid] = s
    return sessions


def codex_import_map() -> dict:
    """Claude session id -> Codex thread id, for sessions Codex's own importer copied."""
    p = os.path.join(CODEX, "external_agent_session_imports.json")
    out = {}
    if os.path.isfile(p):
        try:
            for r in json.load(open(p)).get("records", []):
                src = os.path.basename(r.get("source_path", ""))
                if src.endswith(".jsonl"):
                    out[src[:-6]] = r.get("imported_thread_id")
        except ValueError:
            pass
    return out


# ---------------------------------------------------------------- entire

def entire_remotes(projects) -> dict:
    """repo slug -> clone url for every Entire-enabled project. A dedicated
    checkpoint_remote in .entire/settings.json wins; otherwise Entire keeps the
    checkpoints branch in the project's own origin, so that is used."""
    remotes = {}
    for proj in set(projects):
        p = os.path.join(proj, ".entire", "settings.json")
        if not os.path.isfile(p):
            continue
        try:
            cfg = json.load(open(p))
        except ValueError:
            continue
        if cfg.get("enabled") is False:
            continue
        cr = (cfg.get("strategy_options") or {}).get("checkpoint_remote") or {}
        repo = cr.get("repo")
        if repo:
            if cr.get("provider", "github") == "github" and "://" not in repo and "@" not in repo:
                url = f"https://github.com/{repo}.git"
            else:
                url = repo
        else:
            r = subprocess.run(["git", "-C", proj, "remote", "get-url", "origin"], capture_output=True, text=True)
            url = r.stdout.strip()
            if r.returncode != 0 or not url:
                continue
            parts = re.split(r"[/:]", re.sub(r"\.git$", "", url.rstrip("/")))
            repo = "-".join(x for x in parts[-2:] if x) or "origin"
        remotes[re.sub(r"[^A-Za-z0-9._-]", "-", repo)] = url
    return remotes


def entire_cache_dir(slug: str) -> str:
    return os.path.join(CACHE, "entire", slug)


def entire_refresh(slug: str, url: str):
    d = entire_cache_dir(slug)
    if not os.path.isdir(os.path.join(d, ".git")):
        os.makedirs(os.path.dirname(d), exist_ok=True)
        note(f"cloning checkpoint index for {slug} (metadata only, one-time)…")
        subprocess.run(["git", "clone", "-q", "--filter=blob:none", "--no-checkout", "--depth", "1",
                        "-b", ENTIRE_BRANCH, url, d], check=True)
        subprocess.run(["git", "-C", d, "sparse-checkout", "set", "--no-cone", "/**/metadata.json"], check=True)
        subprocess.run(["git", "-C", d, "checkout", "-q"], check=True)
    else:
        note(f"refreshing checkpoint index for {slug}…")
        subprocess.run(["git", "-C", d, "fetch", "-q", "--depth", "1", "origin", ENTIRE_BRANCH], check=True)
        subprocess.run(["git", "-C", d, "reset", "-q", "--hard", "FETCH_HEAD"], check=True)
    open(os.path.join(d, ".cs-stamp"), "w").write(str(time.time()))


def entire_index(slug: str) -> dict:
    """session id -> best checkpoint {dir, agent, branch, created_at}; cached per HEAD sha."""
    d = entire_cache_dir(slug)
    if not os.path.isdir(os.path.join(d, ".git")):
        return {}
    head = subprocess.run(["git", "-C", d, "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
    cache = os.path.join(d, ".cs-index.json")
    if os.path.isfile(cache):
        try:
            c = json.load(open(cache))
            if c.get("head") == head:
                return c["index"]
        except ValueError:
            pass
    index = {}
    for root, dirs, files in os.walk(d):
        dirs[:] = [x for x in dirs if x != ".git"]
        if "metadata.json" not in files:
            continue
        rel = os.path.relpath(root, d)
        if rel.count("/") != 2:  # <shard>/<checkpoint>/<n>
            continue
        try:
            m = json.load(open(os.path.join(root, "metadata.json")))
        except ValueError:
            continue
        sid = m.get("session_id")
        if not sid:
            continue
        rec = {"dir": rel, "agent": m.get("agent"), "branch": m.get("branch"), "created_at": m.get("created_at") or ""}
        if sid not in index or rec["created_at"] > index[sid]["created_at"]:
            index[sid] = rec
    json.dump({"head": head, "index": index}, open(cache, "w"))
    return index


def entire_show(slug: str, rel_dir: str, name: str) -> bytes:
    d = entire_cache_dir(slug)
    r = subprocess.run(["git", "-C", d, "show", f"HEAD:{rel_dir}/{name}"], capture_output=True)
    if r.returncode != 0:
        die(f"could not read {rel_dir}/{name} from the checkpoint index: {r.stderr.decode().strip()}")
    return r.stdout


# ---------------------------------------------------------------- catalog

def build_catalog(refresh: bool = False):
    sessions = {}
    sessions.update({("claude", k): v for k, v in load_claude().items()})
    sessions.update({("codex", k): v for k, v in load_codex().items()})

    remotes = entire_remotes(s.project for s in sessions.values())
    entire = {}  # session id -> (slug, rec)
    for slug, url in remotes.items():
        d = entire_cache_dir(slug)
        stamp = os.path.join(d, ".cs-stamp")
        have = os.path.isdir(os.path.join(d, ".git"))
        try:
            age = time.time() - float(open(stamp).read() or 0)
        except (OSError, ValueError):
            age = float("inf")
        if refresh or (have and age > ENTIRE_MAX_AGE_S):
            try:
                entire_refresh(slug, url)
            except subprocess.CalledProcessError as e:
                note(f"checkpoint refresh failed for {slug}: {e}")
        elif not have:
            note(f"run `cs --refresh` to index Entire checkpoints for {slug} (restores purged sessions)")
        for sid, rec in entire_index(slug).items():
            entire[sid] = (slug, rec)

    imports = codex_import_map()
    codex_rows = {k[1]: v for k, v in sessions.items() if k[0] == "codex"}
    for (tool, sid), s in sessions.items():
        copy = imports.get(sid) if tool == "claude" else None
        if s.has_transcript():
            s.status = "local"
        elif sid in entire:
            s.status, s.entire = "entire", entire[sid]
        elif copy in codex_rows and codex_rows[copy].has_transcript():
            s.status, s.codex_copy = "codex-copy", copy
        else:
            s.status = "prompts-only"
    return sessions


def index_rows(sessions):
    for s in sorted(sessions.values(), key=lambda s: -s.last):
        when = time.strftime("%Y-%m-%d %H:%M", time.localtime(s.last / 1000)) if s.last else "----------------"
        proj = s.project.rstrip("/").rsplit("/", 1)[-1]
        prompts = [t for _, t in sorted(s.prompts)]
        blob = " ¦ ".join(prompts)[:BLOB_CAP]
        yield "\t".join([s.id, s.tool, when, proj, str(len(prompts)), s.status, blob])


def find_session(sessions, sid: str, tool=None) -> Session:
    hits = [s for (t, i), s in sessions.items() if i == sid and (tool is None or t == tool)]
    if not hits:
        die(f"unknown session {sid}")
    return hits[0]


# ---------------------------------------------------------------- reading turns (compact)

def is_injected(text: str) -> bool:
    """Prompts the harness injected rather than the person typed (slash commands, system reminders)."""
    return text.lstrip().startswith("<")


LOG_RESULT_CAP = 20000   # chars of one tool result kept in the activity log


def claude_turns(path: str):
    """Returns (turns, meta, log). turns = (ts, role, text) for typed prompts and assistant
    text replies. log = (ts, kind, text) for everything incl. tool calls and results."""
    meta = {"cwd": None, "gitBranch": None}
    turns, log = [], []
    with open(path, "rb") as fh:
        for line in fh:
            try:
                h = json.loads(line)
            except ValueError:
                continue
            t = h.get("type")
            if t not in ("user", "assistant") or h.get("isSidechain"):
                continue
            for k in meta:
                if h.get(k) and not meta[k]:
                    meta[k] = h[k]
            ts = parse_iso(h["timestamp"]) if h.get("timestamp") else int(time.time() * 1000)
            c = (h.get("message") or {}).get("content")
            if t == "user":
                blocks = [{"type": "text", "text": c}] if isinstance(c, str) else (c or [])
                for b in blocks:
                    if b.get("type") == "text" and b["text"].strip() and not is_injected(b["text"]):
                        turns.append((ts, "user", b["text"]))
                        log.append((ts, "user", b["text"]))
                    elif b.get("type") == "tool_result":
                        rc = b.get("content")
                        if isinstance(rc, list):
                            rc = "\n".join(x.get("text", "") for x in rc if isinstance(x, dict))
                        log.append((ts, "tool_result", (rc or "")[:LOG_RESULT_CAP]))
            else:
                for b in c or []:
                    if b.get("type") == "text" and b["text"].strip():
                        turns.append((ts, "assistant", b["text"]))
                        log.append((ts, "assistant", b["text"]))
                    elif b.get("type") == "tool_use":
                        log.append((ts, f"tool_call {b.get('name')}", json.dumps(b.get("input"), ensure_ascii=False)[:LOG_RESULT_CAP]))
    return turns, meta, log


ACTIVITY_MARKERS = ("[external_agent_tool_call", "[external_agent_tool_result", "[tool_call", "[tool_result")


def codex_turns(path: str):
    meta = {"cwd": None, "gitBranch": None}
    turns, log = [], []
    with open(path, "rb") as fh:
        for line in fh:
            try:
                h = json.loads(line)
            except ValueError:
                continue
            p = h.get("payload") or {}
            ts = parse_iso(h["timestamp"]) if h.get("timestamp") else int(time.time() * 1000)
            if h.get("type") == "session_meta":
                meta["cwd"] = p.get("cwd")
                meta["gitBranch"] = (p.get("git") or {}).get("branch")
                continue
            if h.get("type") != "response_item":
                continue
            t = p.get("type")
            if t == "message":
                role = p.get("role")
                if role not in ("user", "assistant"):
                    continue
                text = "\n".join(c.get("text", "") for c in p.get("content", []) if c.get("type") in ("input_text", "output_text"))
                if not text.strip() or (role == "user" and is_injected(text)):
                    continue
                if role == "assistant" and text.lstrip().startswith(ACTIVITY_MARKERS):
                    log.append((ts, "tool_activity", text[:LOG_RESULT_CAP]))  # Codex's own importer wrote tool activity as text
                    continue
                turns.append((ts, role, text))
                log.append((ts, role, text))
            elif t in ("function_call", "custom_tool_call", "local_shell_call"):
                name = p.get("name") or t
                args = p.get("arguments") or p.get("input") or p.get("action")
                log.append((ts, f"tool_call {name}", (args if isinstance(args, str) else json.dumps(args, ensure_ascii=False))[:LOG_RESULT_CAP]))
            elif t in ("function_call_output", "custom_tool_call_output", "local_shell_call_output"):
                out = p.get("output")
                if isinstance(out, dict):
                    out = out.get("content") or json.dumps(out, ensure_ascii=False)
                log.append((ts, "tool_result", str(out)[:LOG_RESULT_CAP]))
    return turns, meta, log


def write_activity_log(s: Session, provenance: str, log) -> str:
    """Full record of the session, tool calls and results included, as a markdown sidecar."""
    d = os.path.join(CACHE, "activity")
    os.makedirs(d, exist_ok=True)
    path = os.path.join(d, f"{s.tool}-{s.id}.md")
    origin = "Claude Code" if s.tool == "claude" else "Codex"
    with open(path, "w") as f:
        f.write(f"# {origin} session {s.id}\n\nproject: {s.project}\nsource: {provenance}\n")
        f.write(f"entries: {len(log)}\n\nThis is the full record; the picked-up session only carries prompts and replies.\n\n")
        for i, (ts, kind, text) in enumerate(log, 1):
            when = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(ts / 1000))
            f.write(f"## {i}. {kind} — {when}\n\n")
            if kind.startswith("tool_"):
                f.write("```\n" + text.replace("```", "'''") + "\n```\n\n")
            else:
                f.write(text + "\n\n")
    return path


def merge_and_trim(turns):
    """Merge consecutive same-role turns, cap each, and trim the middle of long sessions."""
    merged = []
    for ts, role, text in turns:
        if merged and merged[-1][1] == role:
            merged[-1] = (merged[-1][0], role, merged[-1][2] + "\n\n" + text)
        else:
            merged.append((ts, role, text))
    capped = []
    for ts, role, text in merged:
        cap = USER_CAP if role == "user" else ASSISTANT_CAP
        if len(text) > cap:
            text = text[:cap] + f"\n[… {len(text) - cap} chars cut]"
        capped.append((ts, role, text))
    total = sum(len(t) for _, _, t in capped)
    if total <= TOTAL_CAP or len(capped) <= HEAD_TURNS + 2:
        return capped
    head, tail = capped[:HEAD_TURNS], capped[HEAD_TURNS:]
    budget = TOTAL_CAP - sum(len(t) for _, _, t in head)
    kept = []
    for turn in reversed(tail):
        if budget - len(turn[2]) < 0:
            break
        kept.insert(0, turn)
        budget -= len(turn[2])
    cut = len(tail) - len(kept)
    marker = (head[-1][0], "user", f"[… {cut} earlier turns omitted to fit the context window …]")
    return head + [marker] + kept


def source_turns(s: Session, sessions):
    """Best available (turns, meta, provenance, activity_log_path) for a session."""
    if s.has_transcript() or s.entire:
        restore(s)
        turns, meta, log = (claude_turns if s.tool == "claude" else codex_turns)(s.transcript)
        provenance = "its transcript" if not s.entire else f"an Entire checkpoint ({s.entire[1]['dir']})"
    elif s.codex_copy:
        copy = find_session(sessions, s.codex_copy, "codex")
        turns, meta, log = codex_turns(copy.transcript)
        meta["cwd"] = meta["cwd"] or s.project
        provenance = f"the copy Codex imported earlier ({s.codex_copy})"
    else:
        turns = [(ts, "user", text) for ts, text in sorted(s.prompts) if text.strip()]
        if not turns:
            die(f"nothing survives for {s.id}: no transcript, no checkpoint, no copy, no prompts")
        meta, log = {"cwd": s.project, "gitBranch": s.branch}, list(turns)
        provenance = "your prompts only; the assistant's replies were not kept"
    if not turns:
        die(f"{s.id} has no prompts or replies to rebuild from")
    return turns, meta, provenance, write_activity_log(s, provenance, log)


def banner_for(s: Session, provenance: str, log_path: str) -> str:
    when = time.strftime("%Y-%m-%d", time.localtime(s.last / 1000)) if s.last else "an earlier date"
    origin = "Claude Code" if s.tool == "claude" else "Codex"
    return (f"<picked_up_session>\nThis is a {origin} session from {when}, rebuilt from {provenance}. "
            "Only prompts and replies are inline; the full record with every tool call and result is at:\n"
            f"  {log_path}\n"
            "Grep or read that file when you need what a command printed or which files were touched. "
            "Pick the conversation up from where it left off; re-read files before trusting an earlier claim about them.\n"
            "</picked_up_session>")


# ---------------------------------------------------------------- restore (verbatim)

def restore(s: Session) -> str:
    if s.has_transcript():
        return s.transcript
    if not s.entire:
        die(f"no checkpoint carries {s.id}; use `cs pickup {s.id}` to rebuild it from what survives")
    slug, rec = s.entire
    data = entire_show(slug, rec["dir"], "full.jsonl")
    if s.tool == "claude":
        os.makedirs(os.path.dirname(s.transcript), exist_ok=True)
        with open(s.transcript, "wb") as f:
            f.write(data)
    else:
        s.transcript = write_codex_rollout(s.id, data.decode("utf-8", "replace").splitlines(), s.project)
    note(f"restored {s.tool} session {s.id} verbatim from checkpoint {rec['dir']} (branch {rec.get('branch')})")
    s.status = "local"
    return s.transcript


# ---------------------------------------------------------------- writers

def codex_base_instructions() -> str:
    newest, newest_m = None, 0
    for r, _, fs in os.walk(os.path.join(CODEX, "sessions")):
        for f in fs:
            if f.endswith(".jsonl"):
                p = os.path.join(r, f)
                m = os.path.getmtime(p)
                if m > newest_m:
                    newest, newest_m = p, m
    if newest:
        try:
            with open(newest) as f:
                first = json.loads(f.readline())
            bi = (first.get("payload") or {}).get("base_instructions", {}).get("text")
            if bi:
                return bi
        except Exception:
            pass
    return "You are Codex."


def codex_model_provider() -> str:
    """The model_provider Codex is configured with; ported threads must use it or every turn is rejected."""
    try:
        import tomllib
        with open(os.path.join(CODEX, "config.toml"), "rb") as f:
            return tomllib.load(f).get("model_provider") or "openai"
    except (OSError, ValueError):
        return "openai"


def write_codex_rollout(tid: str, lines, cwd: str, first_user: str = "") -> str:
    """Write rollout lines under ~/.codex/sessions and register the thread. Returns the path."""
    now = datetime.now()
    now_ms = int(time.time() * 1000)
    day_dir = os.path.join(CODEX, "sessions", now.strftime("%Y"), now.strftime("%m"), now.strftime("%d"))
    os.makedirs(day_dir, exist_ok=True)
    path = os.path.join(day_dir, f"rollout-{now.strftime('%Y-%m-%dT%H-%M-%S')}-{tid}.jsonl")
    with open(path, "w") as f:
        f.write("\n".join(lines) + "\n")
    if not first_user:
        for line in lines:
            try:
                h = json.loads(line)
            except ValueError:
                continue
            if h.get("type") == "event_msg" and (h.get("payload") or {}).get("type") == "user_message":
                first_user = h["payload"].get("message") or ""
                break
    title = (first_user or "picked-up session").replace("\n", " ")[:60]
    preview = (first_user or "")[:120]
    db = sqlite3.connect(os.path.join(CODEX, "state_5.sqlite"), timeout=10)
    if db.execute("select 1 from threads where id=?", (tid,)).fetchone():
        db.execute("update threads set rollout_path=?, archived=0 where id=?", (path, tid))
    else:
        db.execute(
            """insert into threads (id, rollout_path, created_at, updated_at, source, model_provider, cwd, title,
               sandbox_policy, approval_mode, tokens_used, has_user_event, archived, cli_version, first_user_message,
               memory_mode, created_at_ms, updated_at_ms, thread_source, preview, recency_at, recency_at_ms, history_mode)
               values (?,?,?,?,?,?,?,?,?,?,0,1,0,?,?,'enabled',?,?,'user',?,?,?,'legacy')""",
            (tid, path, now_ms // 1000, now_ms // 1000, "cli", codex_model_provider(), cwd, title,
             '{"type":"read-only"}', "on-request", tool_version("codex"), preview, now_ms, now_ms, preview, now_ms // 1000, now_ms),
        )
    db.commit()
    db.close()
    return path


def write_codex_session(turns, meta, banner: str, tid: str = None) -> str:
    """Build a Codex thread from compact turns. Returns the thread id."""
    tid = tid or uuid7()
    cwd = meta.get("cwd") or os.getcwd()
    now_ms = int(time.time() * 1000)
    out = []

    def emit(kind, payload, ts_ms=None):
        out.append(json.dumps({"timestamp": iso(ts_ms or now_ms), "type": kind, "payload": payload}))

    emit("session_meta", {
        "session_id": tid, "id": tid, "timestamp": iso(now_ms), "cwd": cwd,
        "originator": "cs-pickup", "cli_version": tool_version("codex"), "source": "cli",
        "thread_source": "user", "model_provider": codex_model_provider(),
        "base_instructions": {"text": codex_base_instructions()},
        "history_mode": "legacy", "context_window": {"window_id": uuid7()},
        "git": {"branch": meta.get("gitBranch")} if meta.get("gitBranch") else {},
    })
    turn_n, open_turn, first_user = 0, False, None
    for ts, role, text in turns:
        if role == "user":
            if open_turn:
                emit("event_msg", {"type": "task_complete", "turn_id": f"pickup-turn-{turn_n}", "last_agent_message": None, "started_at": ts // 1000}, ts)
            turn_n += 1
            open_turn = True
            emit("event_msg", {"type": "task_started", "turn_id": f"pickup-turn-{turn_n}", "started_at": ts // 1000, "model_context_window": None, "collaboration_mode_kind": "default"}, ts)
            if first_user is None:
                first_user = text
                text = banner + "\n\n" + text
            emit("event_msg", {"type": "user_message", "message": text, "local_images": [], "text_elements": []}, ts)
            emit("response_item", {"type": "message", "role": "user", "content": [{"type": "input_text", "text": text}]}, ts)
        else:
            if not open_turn:
                turn_n += 1
                open_turn = True
                emit("event_msg", {"type": "task_started", "turn_id": f"pickup-turn-{turn_n}", "started_at": ts // 1000, "model_context_window": None, "collaboration_mode_kind": "default"}, ts)
            emit("event_msg", {"type": "agent_message", "message": text, "phase": None, "memory_citation": None}, ts)
            emit("response_item", {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": text}]}, ts)
    if open_turn:
        emit("event_msg", {"type": "task_complete", "turn_id": f"pickup-turn-{turn_n}", "last_agent_message": None, "started_at": turns[-1][0] // 1000}, turns[-1][0])
    write_codex_rollout(tid, out, cwd, first_user=first_user or "")
    with open(os.path.join(CODEX, "history.jsonl"), "a") as f:
        for ts, role, text in turns:
            if role == "user":
                f.write(json.dumps({"session_id": tid, "ts": ts // 1000, "text": text}) + "\n")
    return tid


def write_claude_session(turns, meta, banner: str, sid: str = None) -> str:
    """Build a Claude Code transcript from compact turns. Returns the session id."""
    new = sid is None
    sid = sid or str(uuid.uuid4())
    cwd = meta.get("cwd") or os.getcwd()
    proj_dir = claude_project_dir(cwd)
    os.makedirs(proj_dir, exist_ok=True)
    path = os.path.join(proj_dir, f"{sid}.jsonl")
    common = {"isSidechain": False, "userType": "external", "entrypoint": "cli", "cwd": cwd,
              "sessionId": sid, "version": tool_version("claude"), "gitBranch": meta.get("gitBranch")}
    parent, first, lines = None, True, []
    for ts, role, text in turns:
        uid = str(uuid.uuid4())
        if role == "user":
            if first:
                text, first = banner + "\n\n" + text, False
            rec = {"parentUuid": parent, "type": "user", "message": {"role": "user", "content": text},
                   "uuid": uid, "timestamp": iso(ts), **common}
        else:
            rec = {"parentUuid": parent, "type": "assistant",
                   "message": {"model": "rebuilt", "id": f"msg_{uid[:24]}", "type": "message", "role": "assistant",
                               "content": [{"type": "text", "text": text}], "stop_reason": "end_turn", "stop_sequence": None,
                               "usage": {"input_tokens": 0, "output_tokens": 0}},
                   "requestId": None, "uuid": uid, "timestamp": iso(ts), **common}
        lines.append(json.dumps(rec))
        parent = uid
    with open(path, "w") as f:
        f.write("\n".join(lines) + "\n")
    if new:
        with open(os.path.join(CLAUDE, "history.jsonl"), "a") as f:
            for ts, role, text in turns:
                if role == "user":
                    f.write(json.dumps({"display": text[:2000], "pastedContents": {}, "timestamp": ts, "project": cwd, "sessionId": sid}) + "\n")
    return sid


# ---------------------------------------------------------------- actions

def chdir_project(s: Session):
    if s.project and os.path.isdir(s.project):
        os.chdir(s.project)
    else:
        note(f"project dir {s.project!r} no longer exists; staying in {os.getcwd()}")


def exec_resume(tool: str, sid: str):
    print(f"cs: picking up {tool} session {sid} in {os.getcwd()}", flush=True)
    if tool == "claude":
        os.execvp("claude", ["claude", "--dangerously-skip-permissions", "--resume", sid])
    os.execvp("codex", ["codex", "resume", "--yolo", sid])


def exec_port(target: str, turns, banner: str):
    prompt = banner + "\n\n" + "\n\n".join(f"## {role}\n{text}" for _, role, text in turns)
    print(f"cs: picking up with {target} in {os.getcwd()}", flush=True)
    if target == "gemini":
        os.execvp("gemini", ["gemini", "--yolo", "--prompt-interactive", prompt])
    env = os.environ.copy()
    config = json.loads(env.get("OPENCODE_CONFIG_CONTENT") or "{}")
    config["permission"] = "allow"
    config.setdefault("agent", {}).setdefault("build", {})["permission"] = "allow"
    env["OPENCODE_CONFIG_CONTENT"] = json.dumps(config)
    os.execvpe("opencode", ["opencode", "--auto", "--agent", "build", "--prompt", prompt], env)


def ensure_own_transcript(s: Session, sessions) -> str:
    """Make the session resumable in its own tool: verbatim if possible, else rebuilt under its own id."""
    if s.has_transcript() or s.entire:
        return restore(s)
    turns, meta, provenance, log_path = source_turns(s, sessions)
    turns = merge_and_trim(turns)
    banner = banner_for(s, provenance, log_path)
    if s.tool == "claude":
        write_claude_session(turns, meta, banner, sid=s.id)
        s.transcript = os.path.join(claude_project_dir(meta.get("cwd") or s.project), f"{s.id}.jsonl")
    else:
        write_codex_session(turns, meta, banner, tid=s.id)
        s.transcript = find_session(build_catalog(), s.id, "codex").transcript
    s.status = "local"
    note(f"rebuilt {s.tool} session {s.id} from {provenance} ({len(turns)} turns); full record: {log_path}")
    return s.transcript


def do_pickup(s: Session, sessions, target: str):
    if target not in ("claude", "codex", "opencode", "gemini"):
        die(f"unknown harness: {target}")
    if not shutil.which(target):
        die(f"{target} not found on PATH")
    if target == s.tool:
        ensure_own_transcript(s, sessions)
        chdir_project(s)
        exec_resume(s.tool, s.id)
    turns, meta, provenance, log_path = source_turns(s, sessions)
    turns = merge_and_trim(turns)
    banner = banner_for(s, provenance, log_path)
    chdir_project(s)
    if target in ("opencode", "gemini"):
        exec_port(target, turns, banner)
        return
    if target == "claude":
        new_id = write_claude_session(turns, meta, banner)
    else:
        new_id = write_codex_session(turns, meta, banner)
    note(f"rebuilt as {target} session {new_id} from {provenance} ({len(turns)} turns); full record: {log_path}")
    exec_resume(target, new_id)


def do_port(s: Session, sessions, target: str) -> str:
    if target not in ("claude", "codex"):
        die(f"port supports claude or codex, not {target}")
    if target == s.tool:
        ensure_own_transcript(s, sessions)
        return s.id
    turns, meta, provenance, log_path = source_turns(s, sessions)
    turns = merge_and_trim(turns)
    banner = banner_for(s, provenance, log_path)
    new_id = (write_claude_session if target == "claude" else write_codex_session)(turns, meta, banner)
    note(f"rebuilt as {target} session {new_id} from {provenance} ({len(turns)} turns); full record: {log_path}")
    return new_id


def session_branch(s: Session) -> str:
    """Branch the session ran on, from its transcript when possible."""
    if s.has_transcript():
        _, meta, _ = (claude_turns if s.tool == "claude" else codex_turns)(s.transcript)
        if meta.get("gitBranch"):
            return meta["gitBranch"]
    return s.branch or ""


def claude_token_usage(path: str):
    tot = {"input_tokens": 0, "cache_creation_tokens": 0, "cache_read_tokens": 0, "output_tokens": 0, "api_call_count": 0}
    model, seen = "", set()
    with open(path, "rb") as fh:
        for line in fh:
            try:
                h = json.loads(line)
            except ValueError:
                continue
            if h.get("type") != "assistant":
                continue
            m = h.get("message") or {}
            model = model or m.get("model") or ""
            mid, u = m.get("id"), m.get("usage") or {}
            if not u or mid in seen:
                continue
            seen.add(mid)
            tot["input_tokens"] += u.get("input_tokens", 0) or 0
            tot["cache_creation_tokens"] += u.get("cache_creation_input_tokens", 0) or 0
            tot["cache_read_tokens"] += u.get("cache_read_input_tokens", 0) or 0
            tot["output_tokens"] += u.get("output_tokens", 0) or 0
            tot["api_call_count"] += 1
    return tot, model


def compact_transcript(s: Session, cli_version: str) -> bytes:
    """Entire's compact transcript: one line per prompt/reply, tool calls inline with results."""
    agent = "claude-code" if s.tool == "claude" else "codex"
    out = []
    if s.tool == "claude":
        pending = {}  # tool_use id -> content block awaiting its result
        with open(s.transcript, "rb") as fh:
            for line in fh:
                try:
                    h = json.loads(line)
                except ValueError:
                    continue
                t = h.get("type")
                if t not in ("user", "assistant") or h.get("isSidechain"):
                    continue
                m = h.get("message") or {}
                c = m.get("content")
                ts = h.get("timestamp") or iso(int(time.time() * 1000))
                if t == "user":
                    blocks = [{"type": "text", "text": c}] if isinstance(c, str) else (c or [])
                    for b in blocks:
                        if b.get("type") == "text":
                            out.append({"v": 1, "agent": agent, "cli_version": cli_version, "type": "user", "ts": ts,
                                        "content": [{"id": h.get("uuid") or str(uuid.uuid4()), "text": b["text"]}]})
                        elif b.get("type") == "tool_result" and b.get("tool_use_id") in pending:
                            rc = b.get("content")
                            if isinstance(rc, list):
                                rc = "\n".join(x.get("text", "") for x in rc if isinstance(x, dict))
                            pending[b["tool_use_id"]]["result"] = {"output": (rc or "")[:2000], "status": "error" if b.get("is_error") else "success"}
                else:
                    content = []
                    for b in c or []:
                        if b.get("type") == "text":
                            content.append({"type": "text", "text": b["text"]})
                        elif b.get("type") == "tool_use":
                            blk = {"id": b.get("id"), "input": b.get("input"), "name": b.get("name"), "type": "tool_use"}
                            pending[b.get("id")] = blk
                            content.append(blk)
                    if content:
                        u = m.get("usage") or {}
                        out.append({"v": 1, "agent": agent, "cli_version": cli_version, "type": "assistant", "ts": ts, "id": m.get("id"),
                                    "input_tokens": u.get("input_tokens", 0), "output_tokens": u.get("output_tokens", 0), "content": content})
    else:
        turns, _, log = codex_turns(s.transcript)
        for ts, kind, text in log:
            if kind == "user":
                out.append({"v": 1, "agent": agent, "cli_version": cli_version, "type": "user", "ts": iso(ts), "content": [{"id": str(uuid.uuid4()), "text": text}]})
            elif kind == "assistant":
                out.append({"v": 1, "agent": agent, "cli_version": cli_version, "type": "assistant", "ts": iso(ts), "content": [{"type": "text", "text": text}]})
            else:
                out.append({"v": 1, "agent": agent, "cli_version": cli_version, "type": "assistant", "ts": iso(ts),
                            "content": [{"type": "tool_use", "name": kind, "input": text[:2000]}]})
    return ("\n".join(json.dumps(x, ensure_ascii=False) for x in out) + "\n").encode()


def files_touched(project: str, branch: str):
    if not branch or not os.path.isdir(project):
        return None
    for base in ("origin/main", "main", "origin/master", "master"):
        r = subprocess.run(["git", "-C", project, "diff", "--name-only", f"{base}...origin/{branch}"], capture_output=True, text=True)
        if r.returncode == 0:
            names = [x for x in r.stdout.split("\n") if x]
            return names or None
    return None


def push_checkpoint(slug: str, url: str, files: dict, message: str) -> str:
    """Commit `files` (path -> bytes) on top of the remote checkpoints tip and push. Returns the commit sha."""
    d = entire_cache_dir(slug)
    if not os.path.isdir(os.path.join(d, ".git")):
        entire_refresh(slug, url)
    for attempt in (1, 2):
        subprocess.run(["git", "-C", d, "fetch", "-q", "--depth", "1", "origin", ENTIRE_BRANCH], check=True)
        subprocess.run(["git", "-C", d, "reset", "-q", "--hard", "FETCH_HEAD"], check=True)
        for path, data in files.items():
            blob = subprocess.run(["git", "-C", d, "hash-object", "-w", "--stdin"], input=data, capture_output=True, check=True).stdout.decode().strip()
            subprocess.run(["git", "-C", d, "update-index", "--add", "--cacheinfo", f"100644,{blob},{path}"], check=True)
        tree = subprocess.run(["git", "-C", d, "write-tree"], capture_output=True, text=True, check=True).stdout.strip()
        head = subprocess.run(["git", "-C", d, "rev-parse", "HEAD"], capture_output=True, text=True, check=True).stdout.strip()
        commit = subprocess.run(["git", "-C", d, "commit-tree", tree, "-p", head, "-m", message], capture_output=True, text=True, check=True).stdout.strip()
        r = subprocess.run(["git", "-C", d, "push", "-q", "origin", f"{commit}:refs/heads/{ENTIRE_BRANCH}"], capture_output=True, text=True)
        if r.returncode == 0:
            subprocess.run(["git", "-C", d, "update-ref", "HEAD", commit], check=True)
            subprocess.run(["git", "-C", d, "reset", "-q", "--hard", commit], check=True)
            open(os.path.join(d, ".cs-stamp"), "w").write(str(time.time()))
            return commit
        note(f"push attempt {attempt} rejected ({r.stderr.strip()[-200:]}); refetching")
    die("could not push the checkpoint; the remote kept moving or rejected the push")


def do_attach(s: Session, sessions, branch: str = None):
    remotes = entire_remotes([s.project])
    if not remotes:
        die(f"{s.project} is not Entire-enabled (no .entire/settings.json), so there is no checkpoint branch to attach to")
    slug, url = next(iter(remotes.items()))
    ensure_own_transcript(s, sessions)
    branch = branch or session_branch(s)
    if branch in ("", None, "main", "master") and sys.stdin.isatty():
        typed = input(f"cs: PR branch this session belongs to [{branch or 'none'}]: ").strip()
        branch = typed or branch
    if branch in ("", None, "main", "master"):
        note(f"branch is {branch or 'unknown'}; the checkpoint will carry no PR branch, so a PR dashboard cannot match it")
    cli_version = "0.10.2"
    created = iso(int(time.time() * 1000))
    cid = hashlib.sha256(f"{s.id}:{branch}:{created}".encode()).hexdigest()[:12]
    base = f"{cid[:2]}/{cid[2:]}"
    with open(s.transcript, "rb") as fh:
        full = fh.read()
    turns, _, _ = (claude_turns if s.tool == "claude" else codex_turns)(s.transcript)
    prompt = next((t for _, r, t in turns if r == "user"), "")
    if s.tool == "claude":
        usage, model = claude_token_usage(s.transcript)
    else:
        usage, model = {"input_tokens": 0, "cache_creation_tokens": 0, "cache_read_tokens": 0, "output_tokens": 0, "api_call_count": 0}, "codex"
    agent = "Claude Code" if s.tool == "claude" else "Codex"
    touched = files_touched(s.project, branch)
    common = {"cli_version": cli_version, "checkpoint_id": cid, "strategy": "manual-commit", "checkpoints_count": 1, "files_touched": touched}
    if branch and branch not in ("main", "master"):
        common["branch"] = branch
    session_meta = {**common, "session_id": s.id, "created_at": created, "agent": agent, "model": model,
                    "compact_transcript_start": 0, "token_usage": usage,
                    "session_metrics": {"turn_count": sum(1 for _, r, _ in turns if r == "user")},
                    "attached_after_the_fact": True}
    ckpt_meta = {**common, "sessions": [{"metadata": f"/{base}/0/metadata.json", "transcript": f"/{base}/0/full.jsonl",
                                          "compact_transcript": f"/{base}/0/transcript.jsonl",
                                          "content_hash": f"/{base}/0/content_hash.txt", "prompt": f"/{base}/0/prompt.txt"}],
                 "token_usage": usage}
    files = {
        f"{base}/metadata.json": (json.dumps(ckpt_meta, indent=2) + "\n").encode(),
        f"{base}/0/metadata.json": (json.dumps(session_meta, indent=2) + "\n").encode(),
        f"{base}/0/full.jsonl": full,
        f"{base}/0/transcript.jsonl": compact_transcript(s, cli_version),
        f"{base}/0/prompt.txt": prompt.encode(),
        f"{base}/0/content_hash.txt": f"sha256:{hashlib.sha256(full).hexdigest()}".encode(),
    }
    message = (f"Checkpoint: {cid}\n\nEntire-Session: {s.id}\nEntire-Strategy: manual-commit\nEntire-Agent: {agent}\n"
               f"Attached-After-The-Fact: cs\n")
    note(f"pushing checkpoint {cid} for {s.tool} session {s.id} (branch {branch or 'none'}) to {url}")
    commit = push_checkpoint(slug, url, files, message)
    print(f"cs: checkpoint {cid} pushed as {commit[:12]} on {ENTIRE_BRANCH} of {url}")
    print(f"cs: no commit in {s.project} was touched. Trailer for your next commit on {branch or 'the PR branch'}:")
    print(f"    Entire-Checkpoint: {cid}")


# ---------------------------------------------------------------- picker

def preview(tool: str, sid: str) -> int:
    sessions = build_catalog()
    s = sessions.get((tool, sid))
    if s is None:
        print(f"\033[31mno history for {sid}\033[0m")
        return 1
    print(f"\033[90m{s.tool} · {s.project}\033[0m")
    if s.status == "local":
        size_kb = os.path.getsize(s.transcript) / 1024
        size = f"{size_kb / 1024:.1f}M" if size_kb >= 1024 else f"{size_kb:.0f}K"
        print(f"\033[32mtranscript on disk ({size}) — Enter resumes exactly\033[0m")
    elif s.status == "entire":
        _, rec = s.entire
        print(f"\033[33mtranscript purged; Enter restores it verbatim from Entire checkpoint {rec['dir']} (branch {rec.get('branch')})\033[0m")
    elif s.status == "codex-copy":
        print(f"\033[33mtranscript purged; Enter rebuilds it from the copy Codex imported ({s.codex_copy}), replies kept, tool activity not\033[0m")
    else:
        print("\033[31mtranscript purged; Enter rebuilds it from your prompts only (replies were not kept)\033[0m")
    print()
    for i, (_, text) in enumerate(sorted(s.prompts), 1):
        print(f"{i}. {text[:400]}\n")
    return 0


def clipboard_cmd() -> str:
    for cmd in ("pbcopy", "wl-copy", "xclip -selection clipboard"):
        if shutil.which(cmd.split()[0]):
            return cmd
    return "cat > /dev/null"


def pick(query: str, refresh: bool) -> int:
    if not shutil.which("fzf"):
        die("fzf not found on PATH")
    sessions = build_catalog(refresh=refresh)
    if not sessions:
        die("no sessions found in ~/.claude or ~/.codex")
    me = os.path.abspath(__file__)
    rows = "\n".join(index_rows(sessions))
    # Every prompt is joined into the last field. fzf only searches displayed fields,
    # so it stays displayed, runs off the right edge, and hscroll brings a match into view.
    fzf = [
        "fzf", "--exact", "--delimiter", "\t",
        "--with-nth", "{3}  {2}  {4}  {5}  {6}  {7}",
        "--query", query,
        "--header", "Enter pick up · ^A Claude · ^O Codex · ^P OpenCode · ^G Gemini · all YOLO · ^E Entire · ^Y copy id · exact, space = AND",
        "--preview", f"python3 '{me}' --preview {{2}} {{1}}",
        "--preview-window", "right,55%,wrap",
        "--expect", "ctrl-a,ctrl-o,ctrl-p,ctrl-g,ctrl-e",
        "--bind", f"ctrl-y:execute-silent(printf %s {{1}} | {clipboard_cmd()})+abort",
    ]
    try:
        result = subprocess.run(fzf, input=rows, text=True, stdout=subprocess.PIPE)
    except BrokenPipeError:
        return 130  # fzf went away before reading everything (user aborted)
    if result.returncode != 0 or not result.stdout.strip():
        return result.returncode or 1
    key, _, line = result.stdout.partition("\n")
    sid, tool = line.split("\t", 2)[:2]
    s = find_session(sessions, sid, tool)
    if key == "ctrl-a":
        do_pickup(s, sessions, "claude")
    elif key == "ctrl-o":
        do_pickup(s, sessions, "codex")
    elif key == "ctrl-p":
        do_pickup(s, sessions, "opencode")
    elif key == "ctrl-g":
        do_pickup(s, sessions, "gemini")
    elif key == "ctrl-e":
        do_attach(s, sessions)  # asks for the PR branch when the session's own branch is main/unknown
    else:
        do_pickup(s, sessions, s.tool)
    return 0


def main(argv) -> int:
    if argv[:1] in (["-h"], ["--help"]):
        print(__doc__.strip())
        return 0
    if argv[:1] == ["--index"]:
        signal.signal(signal.SIGPIPE, signal.SIG_DFL)  # `cs --index | head` should just stop
        for row in index_rows(build_catalog()):
            print(row)
        return 0
    if argv[:1] == ["--preview"]:
        return preview(argv[1], argv[2])
    cmd = argv[0] if argv else ""
    if cmd == "port" and len(argv) >= 4 and "--to" in argv:
        target = argv[argv.index("--to") + 1]
        sid = next(a for a in argv[1:] if a not in ("--to", target))
        sessions = build_catalog()
        print(do_port(find_session(sessions, sid), sessions, target))
        return 0
    if cmd in ("pickup", "resume", "restore", "attach") and len(argv) >= 2:
        sessions = build_catalog()
        rest = argv[2:]
        tool_hint = next((a for a in rest if a in ("claude", "codex", "opencode", "gemini")), None)
        branch = rest[rest.index("--branch") + 1] if "--branch" in rest and rest.index("--branch") + 1 < len(rest) else None
        s = find_session(sessions, argv[1])
        if cmd == "pickup":
            do_pickup(s, sessions, tool_hint or s.tool)
        elif cmd == "resume":
            do_pickup(s, sessions, s.tool)
        elif cmd == "restore":
            print(restore(s))
        else:
            do_attach(s, sessions, branch)
        return 0
    refresh = "--refresh" in argv
    query = " ".join(a for a in argv if a != "--refresh")
    return pick(query, refresh)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
