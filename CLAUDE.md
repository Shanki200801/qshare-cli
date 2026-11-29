# CLAUDE.md

Guidance for Claude Code when working in this repository.

## Overview

qshare is an end-to-end encrypted file/folder transfer CLI in Go. Peers pair through a WebSocket
relay using a short code, derive keys with a PAKE, try a direct WebRTC connection, and fall back
to the relay. Design and rationale: `docs/how-it-works.md`.

## Commands

Local Go may be older than `go.mod` requires (1.26). If so, run Go inside `golang:1.26` via Docker.

```bash
go vet ./... && go test -race ./...                 # unit + integration (incl. direct P2P on loopback)
go build -o /tmp/qshare ./cmd/qshare
go build -o /tmp/qshare-relay ./cmd/qshare-relay
PORT=18080 JOINS_PER_MIN=0 /tmp/qshare-relay &
scripts/e2e.sh /tmp/qshare ws://localhost:18080 [MB]  # real-binary e2e matrix
docker build -t qshare-relay .                       # relay image (what Render builds)
```

## Layout

- `cmd/qshare`: Cobra CLI. `main.defaultRelay` is the public relay URL.
- `cmd/qshare-relay`: relay binary. Env vars: `PORT`, `MAX_RELAY_BYTES`, `JOINS_PER_MIN`, `PROXY_HOPS`.
- `internal/session`: the protocol state machine (`Send` / `Receive`). Start here.
- `internal/relayserver`, `internal/relayclient`: WebSocket pairing/forwarding and dialing.
- `internal/p2p`: pion WebRTC; a detached data channel adapted to a byte stream with backpressure.
- `internal/crypto`: HKDF keys, control AEAD, STREAM chunk encryption.
- `internal/wire`: frames `[type][u32 len][payload]` and `ReadLine`.
- `internal/codegen`, `internal/archive`.

## Invariants (don't break these)

- Never read the relay connection through a buffered reader that can read past a message.
  File bytes follow control messages on the same stream. Use `wire.ReadMsg`/`wire.ReadLine`.
- Chunk nonces are counters under `Keys.Data`; control messages use random nonces under `Keys.Control`.
  Never mix them.
- The receiver writes to a temp file and renames only after size + final chunk + sha256 check.
- Treat sender-supplied names and zip entries as untrusted (`safeName`, zip-slip check).
- Protocol changes must keep `internal/session` tests and `scripts/e2e.sh` passing.

## Deploy / release

- Relay: Render free web service `qshare-relay` (Docker, Singapore), URL `https://qshare-relay.onrender.com`.
  CI deploys after tests pass on `main` when the `RENDER_DEPLOY_HOOK` secret is set.
- `.github/workflows/keepalive.yml` pings `/healthz` every 10 min, 06:30–03:00 IST (01:00–21:30 UTC, ~640 h/month),
  leaving headroom in Render's 750 free hours/workspace for the owner's other free service.
- `scripts/install.sh` / `scripts/install.ps1` are the user-facing installers; `install-check.yml` tests them on every release.
- CLI release: push a `v*` tag; `.github/workflows/release.yml` runs GoReleaser.
