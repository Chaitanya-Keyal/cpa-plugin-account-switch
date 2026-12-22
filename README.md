# cpa-plugin-account-switch

Choose which ChatGPT login [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) uses for Codex requests. The choice applies to all clients of the proxy, including model calls from other plugins. It can also [switch automatically](#automatic-mode) when a login hits its usage limit; that is off by default.

Use it with [cswap](https://github.com/NamanJindal121/claudex-swap) v0.3.0 or newer, which shows and switches the account after `cswap codex proxy --setup <address>` ([guide](https://github.com/NamanJindal121/claudex-swap/blob/main/docs/codex.md#the-account-a-proxy-uses)). [ccp](https://github.com/Chaitanya-Keyal/cc-with-proxy) v0.8.3 or newer shows it in `/usage`. Other clients can use the [HTTP API](#switch-accounts).

## Install

Get the plugin library, `account-switch.so` (`.dylib` on macOS, `.dll` on Windows), in one of two ways:

- **Download:** take the zip for CPA's system and processor from the [releases page](https://github.com/Chaitanya-Keyal/cpa-plugin-account-switch/releases) and unpack it. `checksums.txt` there lists each zip's SHA-256. The Linux builds need glibc 2.35 or newer.
- **Build:** run `make` with Go 1.26.10 or newer and a C compiler.

Copy the library into CPA's plugin directory, add the config below and restart CPA. This plugin targets CPA v8.1.23.

```yaml
plugins:
  enabled: true
  dir: /path/to/plugins
  configs:
    account-switch:
      enabled: true
      key: ""  # Set a dedicated random key of at least 32 characters, without spaces.
      state_file: /path/to/private/selection.json
```

Create a private, writable parent directory for the state file and protect the config. The plugin refuses to register with a missing or short key. The resource routes are separate from CPA's management API: use HTTPS and never put the key in a URL.

## Switch accounts

Send `Authorization: Bearer <key>` on all requests under `/v0/resource/plugins/account-switch/`:

- `GET accounts` lists Codex OAuth logins, not API keys.
- `GET select?account=<id>` saves a choice and returns the updated list. Use `id`, not `accountId`. An unknown ID returns 404 without changing the choice.
- `GET auto?enabled=true` or `false` turns [automatic mode](#automatic-mode) on or off and returns the same list.

```json
{"schemaVersion":1,"selected":null,"auto":false,"lastAutoSwitch":null,"accounts":[{"id":"0123456789abcdef","email":"a@example.com","accountId":"example","plan":"plus","status":"ok","retryAt":null}]}
```

`email` and `accountId` are null when unknown. Status is `ok`, `limited` (at its usage limit), `paused` (held back by CPA after another error), `signed-out` or `disabled`. `retryAt` is an ISO timestamp when CPA reports a future retry time. `lastAutoSwitch` is the last automatic move, for example `{"from":"<id>","to":"<id>","at":"2026-12-22T10:00:00Z","reason":"limited"}`; the reason can also be `signed-out` or `disabled`. Errors from these routes have the form `{"error":"message"}`.

The next request uses the new login. A request already running stays on its original login. If the selected login is unavailable and automatic mode is off, the scheduler refuses the request rather than trying another ChatGPT login. Without a choice, if the login disappears, or if the state file is missing or corrupt at startup, CPA routes normally.

Reconnect pinned WebSockets after a switch and resend the full conversation. A client that sends encrypted reasoning back through `/v1/responses` may need a new conversation after a switch.

## Automatic mode

When the chosen login hits its usage limit, is signed out or is disabled, the plugin chooses another usable login and saves it as the new choice. It takes the one with the highest CPA priority, then the first in the list. The request that ran into the limit continues on the new login, unless its answer has already started or CPA's `max-retry-credentials` is 1.

- It never moves early, and never moves back by itself. Short errors such as a 5xx, and limits that CPA keeps to one model, don't cause a move.
- If no login is usable, requests get a 429 with the earliest retry time.
- You can still choose a login by hand. If that login is at its limit, the next request moves on again.
- Nothing happens until a login has been chosen, because CPA already spreads requests over all logins.
- Pinned WebSockets are never moved to another login.
- A move can happen in the middle of a conversation. A client that sends encrypted reasoning back through `/v1/responses` may then get errors until you start a new conversation.

The choice, the mode and the last move survive a restart. v0.1.0 can't read the state file that newer versions write, and acts as if no login were chosen.

## License

[MIT](LICENSE). See [third-party notices](THIRD_PARTY_NOTICES).
