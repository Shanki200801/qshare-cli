# qshare

Send a file or folder to another computer with a short code. End-to-end encrypted,
peer-to-peer when the network allows it, and relayed when it doesn't.

```console
$ qshare send report.pdf
Your code is: 417-amber-falcon-river

On the other computer run:
    qshare receive 417-amber-falcon-river
```

```console
$ qshare receive 417-amber-falcon-river
Incoming file "report.pdf" (2.4 MiB) -> report.pdf
Accept? [Y/n]
Connected directly (peer-to-peer: host 192.168.1.5 <-> host 192.168.1.9)
Received 2.4 MiB via direct, sha256 verified. Saved to report.pdf
```

Inspired by [magic-wormhole](https://github.com/magic-wormhole/magic-wormhole) and
[croc](https://github.com/schollz/croc), written in Go as a learning project.

## Install

**Linux / macOS**

```sh
curl -fsSL https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.sh | sh
```

**Windows**: download `qshare_windows_amd64.zip` from
[Releases](https://github.com/Shanki200801/qshare-cli/releases/latest) and put `qshare.exe` on your PATH.

**From source** (Go 1.26+): `go install github.com/Shanki200801/qshare-cli/cmd/qshare@latest`

## Usage

```sh
qshare send <file-or-folder>          # prints a code
qshare receive <code>                 # saves with the sender's file name
qshare receive <code> -o out.pdf      # choose where to save
qshare receive <code> --yes           # don't ask for confirmation
qshare doctor                         # is the relay up? will direct P2P work on this network?
```

| Flag | Meaning |
|---|---|
| `--ekey <secret>` | Extra secret both sides must enter. Useful if the code may be overheard. |
| `--relay-only` | Skip the direct connection attempt. |
| `--direct-timeout 10s` | How long to try peer-to-peer before falling back to the relay. |
| `--relay <url>` | Use another relay (also `$QSHARE_RELAY`). |

Folders are zipped on the fly and unpacked on the other side.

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

- It sleeps after 15 minutes without traffic. The first transfer after that waits
  about a minute while it wakes up. The CLI retries automatically.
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
