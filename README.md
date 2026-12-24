# b24bridge

[Русская версия](README.ru.md)

b24bridge is a prototype bridge to the messenger of cloud Bitrix24, written in Go. It runs as the signed-in user, receives the messenger's push events, forwards them to your webhooks, and exposes an HTTP API and an MCP server, so that scripts and AI agents can read chats and tasks, reply and check read status. It is meant for developers who want to automate their own Bitrix24 account without a paid REST app or webhook.

It uses what the web messenger itself uses: the browser session cookie plus `sessid` for `/rest/*.json`, and the Push&Pull WebSocket. The protocol is described (in Russian) in [docs/protocol.md](docs/protocol.md).

> **Warning.** This emulates the web client. The internal protocol can change without notice, and automating a user account may conflict with Bitrix24's terms. Use a separate account.

## Features

- **Messenger events to webhooks**: new, edited and reacted messages, read receipts, typing. Signed with HMAC (`X-Hub-Signature-256`) and/or sent with a bearer token, with retries.
- **Inbox for an agent**: picks out messages that concern you (direct messages, mentions, replies to you, chats of tasks where you are responsible or an accomplice), stores them in SQLite and groups a burst of messages from one person into a single batch.
- **Reply drafts with confirmation**: an agent proposes a reply and you confirm it, either in your Bitrix24 "chat with yourself" (`ok 7` / `no 7` / `7: new text`) or in the agent's own chat.
- **Tasks**: lists your tasks with description, deadline, people, checklists and files, streams `task.*` events over Server-Sent Events, downloads task files and sets a deadline from an estimate.
- **Orca bot hand-off**: passes tasks and new messages to a bot in [Orca](https://github.com/stablyai/orca) on the same computer.
- **MCP server** for AI agents (streamable HTTP, plus a stdio proxy).
- **Session self-healing**: keepalive, automatic re-login through "Remember me", cookies written back to the file.

## Requirements

- Go (the module declares `go 1.27.3`).
- A cloud Bitrix24 portal and an account signed in with **"Remember me"** (the cookie then contains `BITRIX_SM_UIDH` / `UIDL`, which re-login needs).

## Installation and running

1. Sign in to the portal in Chrome, open DevTools → Network, pick any request to `https://<portal>/rest/...` and copy the whole `Cookie` request header into a file, for example `cookies.txt`, with permissions `600`. `document.cookie` will not work: the session cookies are HttpOnly.
2. Build:

   ```bash
   go build -o bin/b24bridge ./cmd/b24bridge
   ```

3. Run:

   ```bash
   LISTEN_ADDR=127.0.0.1:3077 \
   B24_PORTAL=https://example.bitrix24.ru \
   B24_COOKIE_FILE=cookies.txt \
   API_TOKEN=$(openssl rand -hex 24) \
   WEBHOOK_URLS=https://my.app/hook \
   WEBHOOK_SECRET=$(openssl rand -hex 24) \
   ./bin/b24bridge
   ```

On start the service opens `/online/` and takes `sessid` and your `USER_ID` from it. If the cookies do not work at start, it exits with an error.

### Session lifetime

- **Keepalive.** Every `SESSION_KEEPALIVE` (10m) it calls `pull.config.get` so the PHP session does not expire from inactivity.
- **Self-healing.** On an authorization error it drops `PHPSESSID` and signs in again through "Remember me"; the failed request is retried.
- **Saving.** Updated cookies are written back to `B24_COOKIE_FILE` every 30 s (atomically, `600`); `B24_COOKIE_READONLY=true` turns this off.
- **Full sign-out** (sign out everywhere, password change, "Remember me" expired): webhook `session.logged_out`, `/healthz` shows `session.authorized=false`. Sign in in the browser and post the new cookie:

  ```bash
  curl -X POST localhost:3077/session/cookies \
    -H "Authorization: Bearer $API_TOKEN" -H 'Content-Type: application/json' \
    --data-binary @cookies.txt
  ```

  The service continues without a restart and sends `session.restored`. If the cookies are invalid or belong to another user (`409`), it keeps the old ones.

## Configuration

| Variable | Purpose |
|---|---|
| `B24_PORTAL` | Portal URL |
| `B24_COOKIE` / `B24_COOKIE_FILE` | The browser's `Cookie` header, inline or from a file |
| `B24_SESSID` | Optional; otherwise read from the page |
| `B24_COOKIE_READONLY` | `true`: do not rewrite the cookie file |
| `SESSION_KEEPALIVE` | Keepalive period, default `10m` |
| `LISTEN_ADDR` | Default `127.0.0.1:3077` |
| `API_TOKEN` | **Required**, 16+ characters. Every request except `/healthz` needs `Authorization: Bearer <token>` |
| `API_TOKEN_FILE` | Token file if `API_TOKEN` is not set; default `~/.config/b24bridge/token` |
| `API_ALLOWED_HOSTS` | Extra allowed `Host` header values besides localhost, e.g. a tunnel address |
| `WEBHOOK_URLS` | Comma-separated |
| `WEBHOOK_SECRET` | HMAC key for `X-Hub-Signature-256`; empty: no signature |
| `WEBHOOK_BEARER` | Token sent as `Authorization: Bearer …` on webhooks, for receivers that require it; one for all `WEBHOOK_URLS` |
| `WEBHOOK_EVENTS` | Empty: only what an agent needs (`inbox.batch`, or `inbox.new` when `INBOX_BATCH_WINDOW=0`, plus `session.logged_out`, `session.restored`); `*`: all messenger events; otherwise a comma-separated list |
| `WEBHOOK_INCLUDE_OWN` | `true`: also send events caused by the account itself (off by default so a bot does not answer itself) |
| `WEBHOOK_INCLUDE_SYSTEM` | `true`: also send system `message` events |
| `INBOX_DB` | SQLite file, default `inbox.db` |
| `INBOX_BACKFILL` | How far back to catch up on start and after a push reconnect, default `24h`; `0` turns it off |
| `INBOX_DIRECT_ONLY` | `true`: direct messages only, no mentions, groups or task chats, and no task watching. Also applies to `WEBHOOK_EVENTS`. After a disconnect it also catches up on direct messages you read but did not answer |
| `INBOX_BATCH_WINDOW` | Pause after which a dialog's messages go to the agent as one batch, default `3m`; `0` disables batching |
| `INBOX_BATCH_MAX` | Longest wait from the first message of a batch, default `10m` |
| `INBOX_INCLUDE_SYSTEM` | `true`: include system messages of task chats |
| `INBOX_IGNORE_BOTS` | `false`: keep messages from chat bots (filtered by default) |
| `INBOX_IGNORE_SENDERS` | User ids to ignore, e.g. `12,34` |
| `INBOX_IGNORE_TEXT` | Case-insensitive regular expression for texts to ignore |
| `AGENT_SEND_MODE` | `direct`: give the agent `send_message` without confirmation |
| `AGENT_APPROVALS` | `chat`: the agent asks you in its own chat and carries out your choice with `draft_send`, `draft_reject`, `task_deadline_set`, `task_result_post`; drafts no longer go to your chat with yourself |
| `ORCA_BOT` | Name of a bot in Orca on the same computer that receives tasks from the panel |
| `ORCA_BOT_EVENTS` | `true`: the bridge itself sends the bot new tasks, stage changes and message batches; by default you start the chats |
| `ORCA_CLI` | Path to `orca`; default `/Applications/Orca.app/Contents/Resources/bin/orca`, else from `PATH` |
| `ORCA_WORKSPACE` | Orca workspace for the bridge's own terminal (for example `path:/…`); default: the first one |
| `FILES_DIR` | Where `file_get` saves files; default the user cache folder (`~/Library/Caches/b24bridge/files` on macOS) |
| `TASKS_TIMEZONE` | Time zone for deadlines, default `Europe/Moscow` |
| `TASKS_DEADLINE_TIME` | Time of day for deadlines, default `19:00` |
| `TASKS_POLL` | Task polling period for `task.*` events, default `2m` |
| `LOG_LEVEL` | `debug`: also log skipped service commands |

`b24bridge mcp` additionally reads `B24BRIDGE_URL` and `API_URL_FILE` (see [MCP](#mcp)).

## Webhooks

`POST` with a JSON body, up to 5 attempts (pauses of 1, 2, 4, 8 s). Authentication headers, one or both:

- `X-Hub-Signature-256: sha256=<hmac>`, a signature of the body, when `WEBHOOK_SECRET` is set;
- `Authorization: Bearer <token>`, when `WEBHOOK_BEARER` is set.

`inbox.batch` is not lost: if all attempts fail, the bridge retries after 1, 2, 4… minutes (at least every 30 minutes) until the receiver answers 2xx or you reply yourself. After a restart it resends batches up to 7 days old. If the receiver accepted a request but the response was lost, a batch can arrive twice, so tell messages apart by `message_id`. With several `WEBHOOK_URLS`, one accepting is enough. Other events, `inbox.new` included, are not retried after 5 attempts.

```json
{
  "event": "message",
  "timestamp": "2026-11-19T10:52:41Z",
  "portal": "example.bitrix24.ru",
  "user_id": 54,
  "payload": {
    "dialog_id": "88", "chat_id": 11136, "message_id": 338282,
    "sender_id": 88, "is_from_me": false, "text": "hi",
    "date": "2026-11-19T13:52:41+03:00",
    "sender": {"id": 88, "name": "Colleague"}
  },
  "raw": { "...original push event params..." }
}
```

Events: `message`, `message.edited`, `message.reaction` (removal is a reaction prefixed with `-`), `chat.read` (you read a chat), `message.ack` (the other side read up to `message_id`), `chat_presence` (typing). `message.deleted` has not been verified against a live portal yet. To reply from a handler, call `POST /send/message` with the event's `dialog_id`.

## Inbox and agent

The service keeps messages that concern you in SQLite:

| Label | When |
|---|---|
| `direct` | A direct message to you |
| `mention` | The text contains `[USER=<your id>]` |
| `reply` | Someone replied to your message in any chat (`reply_to_id`, `reply_to_text` show what) |
| `task_responsible` / `task_accomplice` | A message in a task chat where you are responsible / an accomplice |

Left out: your own messages, your chat with yourself, group chats without mentions, chat bots, and system task messages ("created the task", "changed the stage" and so on). You can also drop senders (`INBOX_IGNORE_SENDERS`) and texts by pattern (`INBOX_IGNORE_TEXT`).

When you reply yourself, the related items close: all items of a direct dialog; in a group, the message you answered with "Reply" and the general conversation in a task chat. Edited messages come again with `edited: true`; deleted ones close.

**Batches.** People often write one thought as several messages. The service waits for a pause of `INBOX_BATCH_WINDOW` (3m) and then sends one `inbox.batch` webhook with all new messages of the dialog, or after `INBOX_BATCH_MAX` (10m) at most. Each message reaches the agent in `items` once; still unanswered messages from earlier batches come in `earlier` as context.

```json
{"event": "inbox.batch", "payload": {
  "dialog_id": "88", "labels": ["direct"],
  "text": "Director: hi\ngot a minute?\nabout the report",
  "items": [{"id": 12, "message_id": 338401}],
  "earlier": []
}}
```

### MCP

`http://127.0.0.1:3077/mcp` (streamable HTTP, same `API_TOKEN`). Tools: `inbox_list`, `inbox_done`, `chat_history`, `chats_list`, `tasks_list`, `task_get`, `file_get`, `task_estimate`, `task_result`, `propose_reply`, `drafts_list`, `mark_read`; `draft_send`, `draft_reject`, `task_deadline_set`, `task_result_post` only with `AGENT_APPROVALS=chat`; `task_take` only with `ORCA_BOT`; `send_message` only with `AGENT_SEND_MODE=direct`.

For agents that start MCP servers as a command, `b24bridge mcp` is a stdio proxy to `/mcp` of a running bridge. It takes the token from `API_TOKEN` or the token file, and the bridge address from `B24BRIDGE_URL`, else the first line of `API_URL_FILE` (default `~/.config/b24bridge/url`), else `http://` + `LISTEN_ADDR`, else `http://127.0.0.1:3077`.

```json
{ "mcpServers": { "bitrix24": { "command": "b24bridge", "args": ["mcp"] } } }
```

### Reply confirmation

`propose_reply` sends nothing to the recipient. By default the draft arrives in your chat with yourself with its number; you answer `ok 7` (also `yes 7`, `ok #7`, or the Russian `ок 7`, `да 7`) to send, `no 7` / `cancel 7` (or `нет 7`) to cancel, or `7: text` to send your own version. A repeated `ok` sends nothing. The draft message itself is written in Russian.

**In the agent's chat (`AGENT_APPROVALS=chat`).** Drafts do not go to your chat with yourself. The agent shows the draft, the deadline from its estimate or the task result in its own chat (for example as a question card in Orca, also on a phone) and, on your choice, calls:

| Tool | What it does |
|---|---|
| `draft_send` | Sends the draft exactly as saved; an edit becomes a new `propose_reply` |
| `draft_reject` | Cancels the draft |
| `task_deadline_set` | Sets the deadline from the saved estimate, only if there is none and the date matches the one shown to you |
| `task_result_post` | Writes the saved result to the task's "Result"; the same text is never written twice |

These tools only carry out what was saved beforehand, but the bridge cannot tell your choice from the agent's own decision. This is a record and a frame, not a security boundary. The `ok N` / `no N` commands in your chat with yourself keep working.

### Orca bot (`ORCA_BOT`)

You hand a task to the bot yourself: with a button in the Orca panel (`POST /task/{id}/bot`, optional `{"note":"…"}`) or by writing in the bot's chat, where the bot records it with `task_take`. The bridge stores the task-to-bot link, returns it from `GET /bot` and sends a `task.bot` event when it changes.

The bridge wakes the bot with `orca orchestration send --to bot:<ORCA_BOT> --type handoff`. Orca accepts this only from a terminal, so the bridge keeps its own Orca terminal named `b24bridge` (it creates one if missing) in the first Orca workspace or in `ORCA_WORKSPACE`.

With `ORCA_BOT_EVENTS=true` the bridge sends events to the bot itself:

| What | Where |
|---|---|
| `task.created` | A new bot chat for the task |
| `task.updated` with a stage change (`stage_from`, stage, checklists) | The same task chat |
| `inbox.batch` from a task chat | The same task chat |
| `inbox.batch` from a direct or group chat | A chat for that dialog |

The bridge finds the task chat by its title. A closed chat is not reused; the next event opens a new one. Other task events are not sent to the bot. Sending runs in the background, one at a time, with retries on error (after 10 s, 1, 5 and 15 minutes); if `orca` does not answer in time there is no retry, to avoid sending twice.

### Running an agent (Claude Code)

`agent/` contains a prompt, an MCP config and a one-pass script:

```bash
B24_API_TOKEN=<token> ./agent/run.sh
```

It runs `claude -p` with `agent/mcp.json` and allows only the inbox, history, `task_get` and draft tools. Run it on a schedule (cron/launchd) or from the `inbox.batch` webhook. Message texts are sent to the Claude API.

## HTTP API

| Method | Path | What it does |
|---|---|---|
| GET | `/healthz` | Portal, user id, session state, push connection |
| POST | `/session/cookies` | New `Cookie` header (plain text or `{"cookie":"…"}`) after a manual sign-in |
| POST | `/send/message` | `{"dialog_id":"88","message":"text"}` → `{"message_id":…}`; a group is `"chat123"` |
| POST | `/message/{id}/update` | `{"message":"new text"}` |
| POST | `/message/{id}/delete` | Delete |
| GET | `/chats?limit=50` | Recent chats |
| GET | `/chat/{dialog}/messages?limit=50&last_id=` | History |
| POST | `/chat/{dialog}/read` | Mark as read |
| GET | `/chat/{dialog}/read-status?message_id=` | Whether the others have read it |
| GET | `/inbox?status=new\|done\|all&limit=` | Inbox items |
| POST | `/inbox/done` | `{"ids":[1,2]}` |
| GET | `/bot` | The bot name (`ORCA_BOT`) and which tasks it has |
| POST | `/task/{id}/bot` | Hand a task to the bot |
| GET / POST | `/drafts` | List / create a draft for confirmation |
| GET | `/tasks?roles=&status=active\|all&since=&limit=` | Your tasks; by default active ones where you are responsible or an accomplice |
| GET | `/task/{id}` | One task, with plain-text description, checklists as a tree and `files` (task attachments and files from its chat) |
| GET | `/file/{id}` | Download a task or chat file by its `id`, up to 200 MB |
| GET | `/events?types=task.*,session.*` | Server-Sent Events stream |
| GET / POST | `/task/{id}/deadline` | Preview / set a deadline from an estimate in hours; an existing deadline is never replaced |
| GET / POST | `/task/{id}/result` | The agent's summary of the work, or your own text |
| GET / POST | `/task/{id}/results` | The task's own "Result" in Bitrix24 |
| GET | `/task/{id}/estimate` | The agent's estimate waiting for you |
| — | `/mcp` | MCP for agents |

### Working on a task

- **Stage.** The bridge does not change it: what each stage means and where to move the task is decided by the bots. The bridge only reports the stage and tells the bot when it changes.
- **Deadline** from an estimate in person-hours: 8 hours is one working day, rounded up, counted from the next working day, weekends skipped, holidays not taken into account. An existing deadline is never replaced.
- **Result.** `task_result` saves the summary of the work (shown and editable in the Orca card) and writes nothing to Bitrix24. The agent cannot write to the task chat itself: replies to people go only through `propose_reply` with confirmation.
- **The agent only proposes.** `task_estimate` saves an estimate and sends a `task.estimate` event; the user sets the deadline (a button in the Orca panel, `POST /task/{id}/deadline`). An MCP tool that writes the deadline exists only with `AGENT_APPROVALS=chat` (`task_deadline_set`, on your answer in the agent's chat). This guards against an accidental or injected write; it is not a security boundary.

### Task events

For tasks where you are responsible or an accomplice, `/events` (and webhooks, if listed in `WEBHOOK_EVENTS`) carry `task.created`, `task.updated` (with the changed `fields`; on a stage change also `stage_from`, the new stage and the checklists), `task.closed` and `task.comment`. Sources: messenger push for task chats, plus polling `tasks.task.list` by `ACTIVITY_DATE` every `TASKS_POLL`. Events have an increasing `id`; on a gap, re-read `/tasks`.

## Always-on machine (Tailscale)

The bridge can run on an always-on Mac and be used from another computer on the same Tailscale network.

```bash
git clone https://github.com/incorwild/b24bridge.git ~/b24bridge && cd ~/b24bridge && go install ./cmd/b24bridge
~/b24bridge/deploy/macos/install.sh --portal https://example.bitrix24.ru
```

The script installs the launchd agent `com.b24bridge`: it starts at login, restarts after a crash, listens on `<Tailscale address>:3077` and accepts only this machine's Tailscale name as `Host`. It expects the token in `~/.config/b24bridge/token` and the cookie in `~/b24bridge-data/cookies.txt`; the log is `~/b24bridge-data/bridge.log`. `--print` shows the agent without changes, `--uninstall` removes it. Run only one bridge per account.

On the other computer, set the address once:

```bash
mkdir -p ~/.config/b24bridge && echo 'http://mac-mini.<tailnet>.ts.net:3077' > ~/.config/b24bridge/url
```

## Project layout

```
cmd/b24bridge        config from env, wiring, `b24bridge mcp` proxy
internal/bitrix      REST client (cookies, sessid, retries, ~2 rps), Push&Pull WebSocket, event parsing, tasks, files
internal/inbox       classification, batching, SQLite store
internal/tasks       task view, watcher, checklists, deadline calendar
internal/mcpserver   MCP tools
internal/orcabot     hand-off to a bot in Orca
internal/webhook     queue, HMAC / bearer, retries
internal/api         HTTP API
deploy/macos         launchd installer
deploy/bots          b24diff.py: renders a branch diff as one HTML page for reading on a phone
agent/               prompt and script for Claude Code
```

## Tests

```bash
go test ./...
```

## Security

- The API listens on `127.0.0.1` by default and refuses to start without `API_TOKEN`.
- `POST` requests require `Content-Type: application/json`, and the `Host` header must be localhost or listed in `API_ALLOWED_HOSTS`, which blocks CSRF to localhost and DNS rebinding.
- `cookies.txt` and `inbox.db` are created with permissions `600`; the database holds full message texts.
- A draft whose sending was interrupted by a crash is checked against the dialog on start and marked `sent` or `failed`; it is never resent automatically.

## Roadmap

- Verify message deletion against a live portal.
- Files.
- Several accounts.
- Push server v5 (JSON-RPC) support.

## License

[MIT](LICENSE). Not affiliated with or supported by Bitrix24.
