# Using qshare

qshare sends a file or folder from one computer to another. One person runs `qshare <file>`
and gets a code; the other runs `qshare <code>`. That's it.

- Works between Windows, macOS and Linux, in any combination.
- No account, no sign-up, no upload to a cloud drive.
- Encrypted end-to-end: nobody in between can read the file, including the relay that
  connects you.
- Works on any network: home Wi-Fi, mobile hotspot, office, with a VPN, Cloudflare
  WARP or Tailscale.

---

## 1. Install (once, on each computer)

**macOS / Linux**: open Terminal and paste:

```sh
curl -fsSL https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.sh | sh
```

**Windows**: open PowerShell (Start menu → type "PowerShell") and paste:

```powershell
irm https://raw.githubusercontent.com/Shanki200801/qshare-cli/main/scripts/install.ps1 | iex
```

Then open a **new** terminal window and check it works:

```sh
qshare --version
```

## 2. Send

```sh
qshare holiday.jpg          # a file
qshare ./holiday-pics       # a whole folder
```

Tip: you can type `qshare ` and then drag the file from Finder or Explorer into the
terminal window to fill in its path.

qshare prints a code and a message you can copy straight into WhatsApp, Telegram, etc.:

```
Your code is: 417-amber-falcon-river

Send this to your friend:
  ----------------------------------------------------------------
  I'm sending you a file with qshare. Run:  qshare 417-amber-falcon-river
  (Don't have qshare? Install it in one line: https://github.com/Shanki200801/qshare-cli#install)
  ----------------------------------------------------------------

Waiting for them to connect... (keep this window open, Ctrl-C to cancel)
```

**Keep the window open** until it says `Sent`. The code is valid for 15 minutes and
works once.

## 3. Receive

```sh
qshare 417-amber-falcon-river
```

qshare shows what's coming and asks before saving:

```
Incoming file "holiday.jpg" (3.0 MiB) -> holiday.jpg
Accept? [Y/n]
Received 3.0 MiB via direct, sha256 verified. Saved to holiday.jpg
```

The file is saved in the folder your terminal is in, under its original name. It never
overwrites anything: if `holiday.jpg` exists you get `holiday (1).jpg`. Folders arrive
as folders.

Useful options:

```sh
qshare 417-amber-falcon-river -o ~/Downloads/pic.jpg   # choose where to save
qshare 417-amber-falcon-river --yes                     # don't ask, just accept
```

---

## Direct vs relay

When the transfer starts, qshare tells you which path it's using:

- **`Connected directly (peer-to-peer ...)`**: the two computers found a way to talk
  directly. This is the fastest path, limited only by your internet speeds.
- **`Using relay`**: a direct path wasn't possible, so the data goes through the qshare
  relay server. It's still fully encrypted, just slower (roughly 1–3 MB/s).

You don't need to do anything either way; qshare picks automatically. Direct usually fails when:

| Situation | What happens | To get direct |
|---|---|---|
| Cloudflare WARP, a VPN, or a corporate network | Relay | Turn the VPN/WARP off for the transfer |
| Some home broadband (carrier-grade NAT) on IPv4 | Direct often still works over IPv6, otherwise relay | Nothing needed |
| Both on the same Wi-Fi | Direct | Nothing needed |
| Tailscale on one or both machines | Works normally (direct or relay) | Nothing needed |

To check a network ahead of time, run `qshare doctor`.

## Troubleshooting

**"Relay not answering yet... retrying"** or a long wait before the code appears
The free relay sleeps between about 3:00 AM and 6:30 AM IST (and briefly after restarts)
and takes up to a minute to wake up. Just wait; qshare retries on its own.

**"no sender is waiting for that code"**
Check the code for typos. If it's right, the sender closed their window, the code is
older than 15 minutes, or it was already used. Ask them to run `qshare <file>` again
for a new code.

**"wrong code or --ekey"**
A word in the code was mistyped. For safety, that code can't be used again; the
sender needs to start over.

**"connection lost"**
One side closed the window or lost internet. Nothing partial is saved; just send again.

**It's slow**
Look for `Using relay`. If you're on a VPN or Cloudflare WARP, turning it off for the
transfer usually gives a direct connection.

**Big files (over 2 GB)**
Direct transfers have no size limit. Relayed transfers are capped at 2 GiB to keep the
free relay running. For bigger files, get a direct connection (see above), or zip/split them.

**`qshare: command not found`**
Open a new terminal window after installing. On macOS/Linux you can also run it as
`~/.local/bin/qshare`.

## Extra security (optional)

The code alone is enough to protect the transfer: a wrong guess burns the code. If
you're worried someone might overhear or see the code, agree on an extra secret
separately (say it on a call, for instance) and both add it:

```sh
qshare secret-plans.pdf --ekey "pineapple"
qshare 417-amber-falcon-river --ekey "pineapple"
```

## All commands

```text
qshare <file-or-folder>          send
qshare <code>                    receive
qshare doctor                    check the relay and whether direct connections will work
qshare send <path> / qshare receive <code>   the long forms (same thing)

Options:
  -o, --output <path>     where to save (receive)
  -y, --yes               accept without asking (receive)
      --ekey <secret>     extra secret both sides must enter
      --relay-only        don't try a direct connection
      --direct-timeout 10s   how long to try direct before using the relay
      --relay <url>       use your own relay server (or set QSHARE_RELAY)
```
