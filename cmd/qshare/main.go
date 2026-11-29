// Command qshare sends files and folders between computers using a short code.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"time"

	"github.com/schollz/progressbar/v3"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Shanki200801/qshare-cli/internal/codegen"
	"github.com/Shanki200801/qshare-cli/internal/p2p"
	"github.com/Shanki200801/qshare-cli/internal/relayclient"
	"github.com/Shanki200801/qshare-cli/internal/session"
)

// Set at build time with -ldflags "-X main.version=... -X main.defaultRelay=...".
var (
	version      = "dev"
	defaultRelay = "wss://qshare-relay.onrender.com/ws"
)

const installURL = "https://github.com/Shanki200801/qshare-cli#install"

func relayAddr(flag string) string {
	if flag != "" {
		return flag
	}
	for _, env := range []string{"QSHARE_RELAY", "RELAY_SERVER"} {
		if v := os.Getenv(env); v != "" {
			return v
		}
	}
	return defaultRelay
}

func main() {
	// `go install ...@vX.Y.Z` doesn't run our ldflags, but Go embeds the module version.
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		version = strings.TrimPrefix(bi.Main.Version, "v")
	}
	var (
		relay         string
		ekey          string
		relayOnly     bool
		directTimeout time.Duration
		noCandidates  bool
	)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	stderrTTY := term.IsTerminal(int(os.Stderr.Fd()))
	opts := func() session.Options {
		return session.Options{
			Relay:         relayAddr(relay),
			Ekey:          ekey,
			RelayOnly:     relayOnly,
			DirectTimeout: directTimeout,
			STUN:          p2p.DefaultSTUN,
			NoCandidates:  noCandidates,
			Log:           func(s string) { fmt.Fprintln(os.Stderr, s) },
			Progress: func(total int64, label string) io.Writer {
				if !stderrTTY {
					return io.Discard
				}
				return progressbar.DefaultBytes(total, label)
			},
		}
	}

	root := &cobra.Command{
		Use:           "qshare",
		Short:         "Send files and folders between computers with a short code",
		Long:          "qshare sends a file or folder to another computer, end-to-end encrypted.\nIt connects the two machines directly when it can, and falls back to a relay when it can't.",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&relay, "relay", "", "relay address (default "+defaultRelay+", or $QSHARE_RELAY)")
	root.PersistentFlags().StringVar(&ekey, "ekey", "", "extra secret both sides must enter (optional)")
	root.PersistentFlags().BoolVar(&relayOnly, "relay-only", false, "don't try a direct peer-to-peer connection")
	root.PersistentFlags().DurationVar(&directTimeout, "direct-timeout", 10*time.Second, "how long to try a direct connection before using the relay")
	root.PersistentFlags().BoolVar(&noCandidates, "debug-no-direct", false, "simulate a network where direct connection is impossible")
	root.PersistentFlags().MarkHidden("debug-no-direct")

	var file string
	send := &cobra.Command{
		Use:     "send <file-or-folder>",
		Short:   "Send a file or folder",
		Example: "  qshare send report.pdf\n  qshare send ./photos",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := file
			if len(args) == 1 {
				path = args[0]
			}
			if path == "" {
				return errors.New("what should I send? usage: qshare send <file-or-folder>")
			}
			o := opts()
			o.Log("Connecting...")
			res, err := session.Send(ctx, o, path, func(code string) {
				fmt.Fprintf(os.Stderr, "\nYour code is: %s\n\n", code)
				fmt.Fprintf(os.Stderr, "Send this to your friend:\n")
				fmt.Fprintf(os.Stderr, "  ----------------------------------------------------------------\n")
				fmt.Fprintf(os.Stderr, "  I'm sending you a file with qshare. Run:  qshare %s\n", code)
				fmt.Fprintf(os.Stderr, "  (Don't have qshare? Install it in one line: %s)\n", installURL)
				fmt.Fprintf(os.Stderr, "  ----------------------------------------------------------------\n\n")
				fmt.Fprintf(os.Stderr, "Waiting for them to connect... (keep this window open, Ctrl-C to cancel)\n")
				if !stderrTTY {
					fmt.Println(code) // machine-readable when piped
				}
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "\nSent %s via %s. sha256 %s\n", human(res.Bytes), res.Path, res.SHA256)
			return nil
		},
	}
	send.Flags().StringVarP(&file, "file", "f", "", "file or folder to send (same as the positional argument)")
	send.Flags().MarkHidden("file")

	var output string
	var yes bool
	receive := &cobra.Command{
		Use:     "receive <code>",
		Aliases: []string{"recv"},
		Short:   "Receive a file or folder",
		Example: "  qshare receive 417-amber-falcon-river",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o := opts()
			accept := func(m session.Meta, dest string) bool {
				kind := "file"
				if m.IsDir {
					kind = "folder"
				}
				fmt.Fprintf(os.Stderr, "Incoming %s %q (%s) -> %s\n", kind, m.Name, human(m.Size), dest)
				if yes || !term.IsTerminal(int(os.Stdin.Fd())) {
					return true
				}
				fmt.Fprint(os.Stderr, "Accept? [Y/n] ")
				line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
				line = strings.ToLower(strings.TrimSpace(line))
				return line == "" || line == "y" || line == "yes"
			}
			res, err := session.Receive(ctx, o, args[0], output, accept)
			if err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "\nReceived %s via %s, sha256 verified. Saved to %s\n", human(res.Bytes), res.Path, res.SavedAs)
			return nil
		},
	}
	receive.Flags().StringVarP(&output, "output", "o", "", "where to save (default: sender's file name in the current directory)")
	receive.Flags().BoolVarP(&yes, "yes", "y", false, "accept without asking")

	doctor := &cobra.Command{
		Use:   "doctor",
		Short: "Check relay reachability and whether your network allows direct connections",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			addr := relayAddr(relay)
			fmt.Printf("Relay: %s\n", addr)
			if u, err := relayclient.URL(addr); err == nil {
				health := strings.Replace(strings.Replace(u, "wss://", "https://", 1), "ws://", "http://", 1)
				health = strings.TrimSuffix(health, "/ws") + "/healthz"
				start := time.Now()
				client := &http.Client{Timeout: 90 * time.Second}
				fmt.Println("  checking (a sleeping free-tier relay can take ~1 min to wake)...")
				if resp, err := client.Get(health); err != nil {
					fmt.Printf("  unreachable: %v\n", err)
				} else {
					resp.Body.Close()
					fmt.Printf("  %s in %v\n", resp.Status, time.Since(start).Round(time.Millisecond))
				}
			}
			servers := []string{"stun.l.google.com:19302", "stun1.l.google.com:19302", "stun.cloudflare.com:3478"}
			fmt.Println("\nIPv4 NAT check (same local UDP port -> several STUN servers):")
			rep, err := p2p.CheckNAT(servers, 3*time.Second)
			if err != nil {
				return err
			}
			fmt.Printf("  local %s\n", rep.Local)
			for _, s := range servers {
				if m, ok := rep.Mapped[s]; ok {
					fmt.Printf("  %-28s sees you as %s\n", s, m)
				} else {
					fmt.Printf("  %-28s %v\n", s, rep.Errors[s])
				}
			}
			fmt.Printf("\nIPv4 verdict: %s\n", rep.Verdict())
			fmt.Println("Notes: only IPv4 is checked. If both peers have IPv6 (common on mobile data),")
			fmt.Println("a direct path may work anyway. Both peers matter, and VPNs often prevent direct connections.")
			return nil
		},
	}

	// Shortcuts: `qshare <file-or-folder>` sends, `qshare <code>` receives.
	root.Use = "qshare <file-or-folder | code>"
	root.Example = "  qshare photo.jpg                  send a file (prints a code)\n" +
		"  qshare ./holiday-pics             send a whole folder\n" +
		"  qshare 417-amber-falcon-river     receive with the code you were given\n" +
		"  qshare doctor                     check your connection"
	root.Args = cobra.MaximumNArgs(1)
	root.Flags().StringVarP(&output, "output", "o", "", "where to save when receiving")
	root.Flags().BoolVarP(&yes, "yes", "y", false, "accept without asking when receiving")
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		if _, err := os.Stat(args[0]); err == nil {
			return send.RunE(cmd, args)
		}
		if _, err := codegen.Nameplate(args[0]); err == nil {
			return receive.RunE(cmd, args)
		}
		return fmt.Errorf("%q is neither a file/folder here nor a qshare code (like 417-amber-falcon-river)", args[0])
	}

	root.AddCommand(send, receive, doctor)
	if err := root.ExecuteContext(ctx); err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(os.Stderr, "\nCancelled.")
			os.Exit(130)
		}
		fmt.Fprintln(os.Stderr, "Error:", friendly(err))
		os.Exit(1)
	}
}

// friendly turns low-level network errors into something a person can act on.
func friendly(err error) string {
	msg := err.Error()
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(msg, "broken pipe") || strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "StatusGoingAway") || strings.Contains(msg, "use of closed") {
		return "connection lost: the other side cancelled or the network dropped. Nothing was saved; run the command again. (" + msg + ")"
	}
	return msg
}

func human(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
