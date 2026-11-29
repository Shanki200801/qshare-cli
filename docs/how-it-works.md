# How qshare works

This walks through one transfer from start to finish, then explains each design decision.

## The big picture

```mermaid
sequenceDiagram
    participant S as Sender
    participant R as Relay (Render)
    participant V as Receiver
    S->>R: WebSocket /ws?room=417&role=send
    R-->>S: WAIT
    Note over S: prints 417-amber-falcon-river
    V->>R: WebSocket /ws?room=417&role=recv
    R-->>S: PAIRED
    R-->>V: PAIRED
    Note over S,V: from here the relay just forwards bytes
    S->>V: PAKE message A
    V->>S: PAKE message B
    Note over S,V: both now hold the same session key
    S->>V: Enc(metadata: name, size, is_dir)
    V->>S: Enc("accept")
    S->>V: Enc(WebRTC offer)
    V->>S: Enc(WebRTC answer)
    S-->>V: direct UDP connection attempt (ICE / STUN)
    S->>V: Enc("direct" or "relay")
    S->>V: encrypted file chunks (over the chosen path)
    S->>V: Enc(sha256 of file)
    V->>S: Enc("ok")
```

## Components

| Package | Job |
|---|---|
| `cmd/qshare` | CLI (Cobra): flags, prompts, progress bar |
| `cmd/qshare-relay` | Relay server binary (reads `PORT`, `MAX_RELAY_BYTES`, ...) |
| `internal/relayserver` | Pairs two WebSockets per room and forwards bytes. Rate limiting, byte cap, keep-alive pings |
| `internal/relayclient` | Dials the relay with retries (free tier cold start) and exposes it as a byte stream |
| `internal/session` | The protocol state machine for `Send` and `Receive` |
| `internal/crypto` | HKDF key schedule, control-message AEAD, chunked STREAM encryption |
| `internal/p2p` | WebRTC (pion): offer/answer, ICE, data channel as a byte stream with backpressure |
| `internal/wire` | Framing (`[type][len][payload]`) and an exact line reader |
| `internal/codegen` | Code generation (`crypto/rand`) and parsing |
| `internal/archive` | Zip a folder, and unzip safely (zip-slip protection) |

## Step by step

### 1. The code: nameplate + password

`417-amber-falcon-river`

- **`417` is the nameplate**: a public room number. The relay needs it to pair two
  connections, so it is not secret.
- **`amber-falcon-river` is the password**: 3 words from a 256-word list, so 2^24 ≈ 16.7
  million combinations. It never leaves the two machines.

The code is generated with `crypto/rand`, not `math/rand`. `math/rand` is predictable
and must never be used for secrets.

16.7 million sounds small next to a 256-bit key. It's enough here because of the PAKE (next step):
an attacker gets **one online guess per code**, not unlimited offline guesses.

### 2. Rendezvous over WebSocket

Both peers open a WebSocket to `wss://qshare-relay.onrender.com/ws?room=417&role=...`.

- Sender: the relay answers `WAIT\n` and remembers the connection under room 417.
- Receiver: the relay finds the waiting sender, removes the room (**one-time use**),
  sends `PAIRED\n` to both, and starts forwarding bytes in both directions.

Why WebSocket and not raw TCP? Free platforms (Render, Koyeb, Cloud Run...) only route
HTTP(S) to your app. A WebSocket starts as an HTTP request, so it gets through. It
also uses port 443 with TLS, which corporate and campus firewalls allow. In Go,
`websocket.NetConn` wraps it as a normal `net.Conn`, so the rest of the code just
sees a byte stream.

The relay is also hardened:
- **Rate limits per IP**: 60 connection attempts per minute. Separately, 10 lookups of
  rooms that don't exist, which slows down scanning for room numbers.
- **2 GiB cap** on relayed bytes per transfer, to protect the free egress quota.
- **Pings** every 20 s, so the platform's proxy doesn't close idle sockets.
- **A reader goroutine per connection.** It notices when a waiting sender disconnects,
  so the room is freed, and it keeps answering pings.

### 3. PAKE: turning a short code into a strong key

The original prototype used `key = SHA256(code)`. The problem is that anyone who sees the
ciphertext, including the relay operator, can try all ~115k possible prototype codes offline in
milliseconds.

**PAKE (Password-Authenticated Key Exchange)** fixes this. qshare uses
[`schollz/pake`](https://github.com/schollz/pake), the same library croc uses. It
implements the PAKE2 protocol from Boneh & Shoup's textbook (SPAKE2 family) on the
P-256 elliptic curve:

1. Each side picks a random secret scalar and sends an elliptic-curve point that is
   "blinded" by the password.
2. Each side combines the other's point with its own secret and the password. This
   is essentially an **Elliptic-Curve Diffie-Hellman** exchange where the password is
   mixed in.
3. If both used the same password, they compute the same shared secret. If not,
   they get unrelated keys.

Properties:
- An eavesdropper (or the relay) sees two curve points that reveal nothing usable
  about the password. **No offline guessing.**
- An active attacker can guess **once per run**. A wrong guess just produces a
  different key, the transfer fails, and the code is burned.
- It's also Diffie-Hellman, so the session key is fresh every time. Recording the
  traffic and learning the code later doesn't help (**forward secrecy**).

The PAKE output is expanded with **HKDF-SHA256** into two independent keys:
- `Control`: for small messages (metadata, offers, acks), AES-256-GCM with random nonces.
- `Data`: for the file stream, AES-256-GCM with counter nonces (next section).

The optional `--ekey` is mixed into the HKDF salt, so both sides must also enter it.

**Key confirmation:** the first encrypted message (metadata) proves the keys match. If
the receiver can't decrypt it, it sends a plaintext `wrong code` error, and both sides
stop before any file data moves.

### 4. Direct connection with WebRTC (the P2P part)

Most computers sit behind **NAT**. Your router gives your laptop a private address
like 192.168.1.5 and shares one public IP among everyone at home. Nobody outside can
connect *in* to your laptop, so two NAT'd peers can't simply dial each other.

The fix is **UDP hole punching**, packaged by WebRTC's **ICE** (Interactive
Connectivity Establishment):

1. **Candidates.** Each peer lists every address it might be reachable at:
   - *host* candidates: its own LAN IPs. These work if both peers are on the same network.
   - *server-reflexive* (srflx) candidates: its public IP:port, learned by asking a
     **STUN** server (Google's and Cloudflare's free ones) "what address do you see me as?"
2. **Signaling.** The peers exchange these in an SDP offer/answer. qshare sends them
   **through the relay, encrypted with the PAKE key**.
3. **Connectivity checks.** Both peers send UDP packets to each other's candidates at
   the same time. An outgoing packet opens a mapping in your own NAT, so when the
   other side's packet arrives, the NAT lets it through. That's the "hole".
4. The first pair that works wins. On top of it, WebRTC runs **DTLS** (TLS for UDP)
   and **SCTP**, which gives a reliable, ordered stream: the *data channel*.

Why encrypt the signaling? The SDP contains the DTLS certificate **fingerprint**. If a
malicious relay could edit it, it could put itself in the middle of the "direct"
connection. Encrypted and authenticated with the PAKE key, the relay can't tamper
with it.

**When it fails.** Some NATs (symmetric NAT, common on mobile carriers and carrier-grade
NAT) choose a new public port for every destination, so the port STUN reports is wrong
for the peer. Hole punching then fails. The usual WebRTC answer is a TURN server
(a relay for UDP), but that costs bandwidth. qshare already has a relay, so it **falls
back to the WebSocket relay**:
- The sender waits up to `--direct-timeout` (10 s) for the data channel to open.
- Then it tells the receiver `direct` or `relay` (encrypted), and both use that path.

Implementation details worth knowing (in `internal/p2p`):
- **Pre-negotiated data channel** (`Negotiated: true, ID: 0`): both sides create it
  themselves, so no extra round-trip is needed to announce it.
- **Detached mode**: the channel is used as a raw `io.ReadWriteCloser`. A data channel
  is *message*-based, so an adapter turns it into a byte stream. It splits writes
  into 16 KiB messages and buffers partial reads.
- **Backpressure**: writing is paused while more than 1 MiB is queued
  (`BufferedAmount`). Otherwise a fast disk would push the whole file into RAM faster
  than the network can send it.

### 5. Encrypting the file: chunked AEAD ("STREAM")

You can't encrypt a 10 GB file as one AES-GCM message (it would have to fit in memory),
so it's split into 64 KiB chunks. Encrypting chunks independently opens new attacks,
though: an attacker could **drop**, **reorder**, **duplicate** or **truncate** them.

qshare uses the STREAM construction (Hoang, Reyhanitabar, Rogaway & Vizár, 2015):

```
chunk i:   [flag (1B)] [length (4B)] [AES-256-GCM ciphertext + 16B tag]
nonce  = 00000000 || i (8 bytes, big-endian)   <- implicit counter
AAD    = flag      (1 = last chunk, 0 = more)
```

- Reorder or drop a chunk and the counter doesn't match the nonce it was sealed with,
  so decryption fails.
- Truncate the stream and the receiver never sees an authenticated `final` chunk. It
  reports `transfer truncated` instead of accepting a short file.
- Flip a `0` flag to `1` to end early and the AAD doesn't match, so decryption fails.
- Counter nonces never repeat under one key, and each transfer gets a new key from
  the PAKE, so a nonce is never reused. (Nonce reuse is the one thing that
  catastrophically breaks GCM.)

The tests in `internal/crypto/crypto_test.go` actually perform these attacks.

### 6. Receiving safely

- The output is written to a **temp file** and renamed only after the full stream
  decrypts, the size matches, and the SHA-256 matches. A failed transfer leaves
  nothing behind.
- The sender's file name is **untrusted input**: `../../.bashrc` becomes `.bashrc` in
  the current directory (`safeName`). Existing files are never overwritten (`report (1).pdf`).
- Folders arrive as a zip. Unzipping rejects entries that would escape the target folder
  (**zip slip**) and skips symlinks.

## Bugs fixed from the original prototype

| Prototype bug | Effect | Fix |
|---|---|---|
| `fmt.Sscanf("%s[^:]:%s")`: Go has no `[^:]` scansets, and `%s` reads to whitespace | **Every** handshake failed with "invalid handshake" | Explicit protocol; room and role are URL query params |
| A `bufio.Reader` peeked at the handshake and was then thrown away | The handshake bytes (and the start of the file) were lost | `wire.ReadLine` reads byte by byte and never over-reads; a regression test covers it |
| Rate limiting ran before the handshake was parsed, so the code was always `""` | 5 connections/min **globally**, plus a 2 s stall in `Accept` per client | Per-IP limits after parsing, inside the goroutine |
| `select {}` after pairing | Every connection's goroutine leaked forever | Wait on bridge completion; close both sides |
| `key = SHA256(code)`, `math/rand`, ~115k codes | Relay could brute-force any transfer offline | PAKE + `crypto/rand` |
| Random-nonce chunks with no order or final marker | Chunks could be dropped, reordered or truncated undetected | STREAM construction |
| Receiver saved everything as `Received_file` and never unzipped | Folders arrived as an unnamed zip | Metadata message; safe unzip |
| Raw TCP on :4000 | Can't run on any free PaaS | WebSocket on `$PORT` |

## Testing

| Layer | What | Where |
|---|---|---|
| Unit | Chunk boundaries (0, 1, 64 KiB±1); tamper, reorder, truncate, forged final flag; wrong key; zip slip; code parsing; no over-read | `internal/*/..._test.go` |
| Integration | Real relay (`httptest`) + both sessions in one process: relay path, **direct path** (asserts the relay carried only ~6 KB for a 5 MB file), forced fallback, wrong code, `--ekey` mismatch, folders | `internal/session/session_test.go` |
| End-to-end | Real binaries as separate processes against a relay container: 0 B to 200 MiB, direct/relay/fallback, folders with spaces, wrong code, 3 parallel transfers; sha256 compared | `scripts/e2e.sh` |
| Deployed | The same e2e script against `wss://qshare-relay.onrender.com` | manual |
| Cross-network | Laptop sends; a GitHub-hosted runner installs the release and receives | `.github/workflows/remote-receive.yml` |
| Cross-OS | Full test suite on Linux, macOS, Windows | CI |

All tests run with `-race` in CI.

### Measured results

| Setup | Size | Path | Time |
|---|---|---|---|
| Same machine, local relay container | 200 MiB | relay | ~2 s |
| Same machine, local relay container | 200 MiB | direct | ~6 s |
| Same machine, public Render relay | 50 MiB | relay | 17 s |
| Laptop (home ISP + Cloudflare WARP) → GitHub runner (Azure), public relay | 20 MiB | relay (direct failed, see below) | ~17 s |
| Laptop (home broadband, Airtel) → MacBook (phone hotspot, Jio), WARP off | 50 MiB | **direct over IPv6**; relay carried 7.4 KB | ~67 s (hotspot-limited, ~0.8 MB/s) |

How to read these:
- On one machine, "direct" is loopback, so it only measures overhead. pion's SCTP
  is slower than plain TCP there.
- Through the public relay, every byte goes laptop → Render (Singapore) → receiver,
  at roughly 1–3 MB/s on the free tier. That's the cost a working direct path avoids.

**Why the cross-network test fell back to the relay**: `qshare doctor` on each side showed:
- The GitHub runner has an *endpoint-independent* (cone) NAT: the same public port
  for every STUN server.
- The laptop, behind Cloudflare WARP, has an *endpoint-dependent* (symmetric) NAT:
  a different public port per destination.

Both sides gathered server-reflexive candidates (`host×12 srflx×8` vs `host×4 srflx×4`),
so STUN worked and outbound UDP wasn't blocked. `doctor` measures NAT *mapping* only.
The rest is **inferred** from the failure: either the runner's NAT *filters* by
source port (common for cloud NAT), or WARP drops unsolicited inbound UDP. With a
symmetric mapping on one side, either one defeats hole punching. The fallback did
exactly its job.

**Cross-network direct, verified:** laptop on home broadband → MacBook on a phone
hotspot, two different ISPs. ICE picked an **IPv6 host↔host** pair
(`2401:4900:…` ↔ `2409:40f2:…`). The relay forwarded only 7.4 KB of handshake and
signaling for the 50 MiB file, and both sides reported the same sha256. Notably, the
laptop's IPv4 NAT was symmetric (likely carrier-grade NAT), so IPv4 hole punching would
have failed. IPv6 needs no NAT, only a firewall that allows the outbound-initiated flow.
That's why `doctor` labels its verdict IPv4-only.

## Known limitations / future work

- **Diagnosing it:** `qshare doctor` reports the relay's health and your NAT type
  (it asks several STUN servers from one UDP socket and compares the ports they
  see). When the direct path fails, `send` prints both sides' ICE candidate counts.
- **No TURN server.** Two peers behind symmetric NAT use the relay. That's fine,
  just slower and capped at 2 GiB.
- **No resume.** An interrupted transfer starts over. Resume would need the receiver
  to report how many chunks it verified, and the sender to seek to that point
  (the STREAM counter makes this natural).
- **Free-tier relay.** It's kept warm 06:30–03:00 IST. Outside that window, cold starts take about a minute, and Render can restart it at
  any time (in-flight relayed transfers would drop).
- **Single relay instance.** Rooms live in memory. Scaling out would need sticky
  routing by room, or a shared store like Redis pub/sub.
- **Direct-path throughput.** It's limited by pion's SCTP implementation. QUIC
  (e.g. `quic-go`) over the punched UDP hole would be faster.
