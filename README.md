# qshare

Send a file or folder to another computer with a short code. End-to-end encrypted,
peer-to-peer when the network allows it, and relayed when it doesn't.

```console
$ qshare holiday.jpg
Your code is: 417-amber-falcon-river
```

```console
$ qshare 417-amber-falcon-river
Received 3.0 MiB via direct, sha256 verified. Saved to holiday.jpg
```

Works on Windows, macOS and Linux, on any network (VPNs, Cloudflare WARP and Tailscale included).
No accounts, nothing stored in the cloud.

**New here? Read the [usage guide](docs/usage.md).** It covers everything, with troubleshooting.

## Install

**macOS / Linux** (Terminal):

```sh
curl -fsSL https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.sh | sh
```

**Windows** (PowerShell):

```powershell
irm https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.ps1 | iex
```

Or download a binary from [Releases](https://github.com/Shanki200801/qshare-cli/releases/latest),
or `go install github.com/Shanki200801/qshare-cli/cmd/qshare@latest` (Go 1.26+).

## Usage

```sh
qshare <file-or-folder>               # send: prints a code + a message to forward to your friend
qshare <code>                         # receive: saves with the sender's file name
qshare <code> -o out.pdf --yes        # choose where to save, don't ask
qshare doctor                         # is the relay up? will direct P2P work on this network?
```

| Flag | Meaning |
|---|---|
| `--ekey <secret>` | Extra secret both sides must enter. Useful if the code may be overheard. |
| `--relay-only` | Skip the direct connection attempt. |
| `--direct-timeout 10s` | How long to try peer-to-peer before falling back to the relay. |
| `--relay <url>` | Use another relay (also `$QSHARE_RELAY`). |

Inspired by [magic-wormhole](https://github.com/magic-wormhole/magic-wormhole) and
[croc](https://github.com/schollz/croc).

## How it works

1. **Rendezvous.** Both sides connect to a small relay over a WebSocket. The first
   number in the code (`417`) is the room; the relay pairs the two connections.
2. **Key exchange.** The words (`amber-falcon-river`) are a password fed into a
   PAKE (password-authenticated key exchange). Both sides end up with the same
   strong key. Neither the relay nor an eavesdropper learns it or can guess the
   words offline. A wrong code fails immediately and burns the room.
3. **Direct connection.** The peers exchange WebRTC offers through the relay
   (encrypted) and try to connect directly, using STUN to punch through NAT.
4. **Fallback.** If no direct path opens within 10 s, the data keeps flowing
   through the relay, still end-to-end encrypted.
5. **Transfer.** The file is streamed in 64 KiB AES-256-GCM chunks with counter
   nonces and a "final" flag, so tampering, reordering and truncation are all
   detected. The receiver checks a SHA-256 of the whole file before it keeps it.

The full write-up is in [docs/how-it-works.md](docs/how-it-works.md).

## Public relay

The default relay is `wss://qshare-relay.onrender.com/ws`, running on Render's free tier:

- It's kept awake from 6:30 AM to 3:00 AM IST. Outside those hours, the first transfer
  waits about a minute while it wakes up. The CLI retries automatically.
- Relayed transfers are capped at 2 GiB. Direct transfers don't go through the relay and have no cap.

### Run your own relay

```sh
docker build -t qshare-relay .
docker run -p 8080:8080 qshare-relay
qshare send file.txt --relay ws://localhost:8080
```

Environment variables: `PORT` (default 8080), `MAX_RELAY_BYTES` (default 2 GiB, `0` = unlimited),
`JOINS_PER_MIN` (per-IP rate limit, default 60, `0` = off), and `TRUST_PROXY=1` when behind a
reverse proxy, so the rate limiter sees real client IPs.

## Development

```sh
go test -race ./...                                  # unit + integration tests
go build -o /tmp/qshare ./cmd/qshare
go build -o /tmp/qshare-relay ./cmd/qshare-relay
PORT=18080 JOINS_PER_MIN=0 /tmp/qshare-relay &
scripts/e2e.sh /tmp/qshare ws://localhost:18080       # real-binary end-to-end matrix
```

To release, push a tag like `v1.1.0`. GitHub Actions runs GoReleaser and publishes the binaries.
