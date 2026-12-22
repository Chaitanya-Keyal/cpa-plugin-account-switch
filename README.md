# cpa-plugin-account-switch

Choose which ChatGPT login [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) uses for Codex requests. The choice applies to all clients of the proxy, including model calls from other plugins. It does not switch automatically when a login hits a limit.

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

Send `Authorization: Bearer <key>` on both requests under `/v0/resource/plugins/account-switch/`:

- `GET accounts` lists Codex OAuth logins, not API keys.
- `GET select?account=<id>` saves a choice and returns the updated list. Use `id`, not `accountId`. An unknown ID returns 404 without changing the choice.

```json
{"schemaVersion":1,"selected":null,"accounts":[{"id":"0123456789abcdef","email":"a@example.com","accountId":"example","plan":"plus","status":"ok","retryAt":null}]}
```

`email` and `accountId` are null when unknown. Status is `ok`, `limited`, `signed-out` or `disabled`. `retryAt` is an ISO timestamp when CPA reports a future retry time. Errors from the two routes have the form `{"error":"message"}`.

The next request uses the new login. A request already running stays on its original login. If the selected login is unavailable, the scheduler refuses the request rather than trying another ChatGPT login. Without a choice, if the login disappears, or if the state file is missing or corrupt at startup, CPA routes normally.

Reconnect pinned WebSockets after a switch and resend the full conversation. A client that sends encrypted reasoning back through `/v1/responses` may need a new conversation after a switch.

## License

[MIT](LICENSE). See [third-party notices](THIRD_PARTY_NOTICES).
