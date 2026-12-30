package nag

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// SSH reaches the node through the operator's own ssh client.
//
// The system binary is used rather than a Go ssh library, and that is a choice,
// not laziness. It means this command inherits ~/.ssh/config, the agent, jump
// hosts, per-host keys and known_hosts as they are already configured — the
// operator's existing way into their hypervisor keeps working, and pvecli does
// not become a second place where host keys are trusted.
type SSH struct {
	Host           string
	User           string
	Identity       string
	IdentitiesOnly bool
}

// Target is what appears in messages: what pvecli is about to log into.
func (s SSH) Target() string { return s.User + "@" + s.Host }

// Look reports whether an ssh client exists at all.
func (s SSH) Look() error {
	if _, err := exec.LookPath("ssh"); err != nil {
		return errors.New("« ssh » est introuvable dans le PATH.\n\n" +
			"Cette commande modifie un fichier sur le disque du nœud : aucun endpoint de\n" +
			"l'API PVE n'y donne accès, il faut donc un shell")
	}
	return nil
}

// Runner feeds the script to `sh -s` on the node.
//
// The script travels on stdin instead of being passed as an argument: it spans
// several lines and carries quotes, and an argument would be re-parsed by the
// remote login shell — one more shell to reason about, for nothing.
//
// BatchMode=yes is deliberate. Without it, a node that does not accept the key
// drops into an interactive password prompt in the middle of a pipeline; with
// it, the failure is immediate and says what is wrong.
func (s SSH) Runner() Runner {
	return func(ctx context.Context, script string) (string, error) {
		var stdout, stderr bytes.Buffer
		err := s.Run(ctx, script, &stdout, &stderr)
		return stdout.String(), err
	}
}

// Run executes script on the node and copies both streams as they arrive.
//
// Runner buffers them, which is right for a short patch. An apt full-upgrade
// takes minutes and writes its progress as it goes: waiting until the end
// would look exactly like a hung command. ServerAlive keeps a long, quiet
// dpkg postinst from being cut by a NAT that drops idle TCP.
func (s SSH) Run(ctx context.Context, script string, stdout, stderr io.Writer) error {
	return s.run(ctx, script, stdout, stderr, nil)
}

// RunFresh runs script over a NEW connection, authenticated by a key. A shared
// ControlMaster socket would answer even when the node no longer accepts
// anyone, which proves nothing after a firewall or sshd change.
func (s SSH) RunFresh(ctx context.Context, script string, stdout io.Writer) error {
	return s.run(ctx, script, stdout, nil, []string{
		"-o", "ControlPath=none", "-o", "PreferredAuthentications=publickey",
	})
}

// VerifyIdentity checks that the advertised public key completed OpenSSH
// authentication, even when an existing SSH config offers other keys.
func (s SSH) VerifyIdentity(ctx context.Context, script, fingerprint string) error {
	s.IdentitiesOnly = true
	var transcript bytes.Buffer
	if err := s.run(ctx, script, io.Discard, &transcript, []string{
		"-v", "-o", "ControlPath=none", "-o", "StrictHostKeyChecking=yes",
		"-o", "PreferredAuthentications=publickey",
	}); err != nil {
		return err
	}
	transcriptResult := false
	for line := range bytes.SplitSeq(transcript.Bytes(), []byte("\n")) {
		if accepted, ok := bytes.CutPrefix(line, []byte("debug1: Server accepts key: ")); ok {
			// A later key may be accepted if signing with this one fails.
			fingerprintFound := false
			for _, field := range bytes.Fields(accepted) {
				if string(field) == fingerprint {
					fingerprintFound = true
					break
				}
			}
			transcriptResult = fingerprintFound
		}
	}
	if !transcriptResult {
		return fmt.Errorf("OpenSSH n'a pas confirmé l'authentification avec la clé dédiée sur %s", s.Target())
	}
	return nil
}

// missingIdentity spots a key OpenSSH would drop anyway. Given through -i, it
// warns about each one on every call, and a stock setup lacks most defaults.
func missingIdentity(file string) bool {
	if rest, ok := strings.CutPrefix(file, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		file = filepath.Join(home, rest)
	} else if strings.HasPrefix(file, "~") {
		return false
	}
	_, err := os.Stat(file)
	return errors.Is(err, os.ErrNotExist)
}

func (s SSH) run(ctx context.Context, script string, stdout, stderr io.Writer, options []string) error {
	var errBuf bytes.Buffer
	errOut := io.Writer(&errBuf)
	if stderr != nil {
		errOut = io.MultiWriter(&errBuf, stderr)
	}
	if stdout == nil {
		stdout = io.Discard
	}

	args := []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=40",
	}
	if s.Identity != "" {
		args = append(args, "-i", s.Identity)
		if s.IdentitiesOnly {
			args = append(args, "-o", "IdentitiesOnly=yes")
		} else {
			// Supplying -i replaces OpenSSH's implicit IdentityFile defaults.
			// Include its effective identities so the old access still works.
			config, err := exec.CommandContext(ctx, "ssh", "-G", "--", s.Target()).Output()
			if err != nil {
				return fmt.Errorf("lecture des identités OpenSSH de %s : %w", s.Target(), err)
			}
			for line := range bytes.SplitSeq(config, []byte("\n")) {
				if file, ok := bytes.CutPrefix(line, []byte("identityfile ")); ok && len(file) != 0 && string(file) != s.Identity && !missingIdentity(string(file)) {
					args = append(args, "-i", string(file))
				}
			}
		}
	}
	args = append(args, options...)
	args = append(args, "--", s.Target(), "sh", "-s")
	c := exec.CommandContext(ctx, "ssh", args...)
	c.Stdin = strings.NewReader(script)
	c.Stdout = stdout
	c.Stderr = errOut
	c.Env = os.Environ()

	if err := c.Run(); err != nil {
		return s.failure(err, errBuf.String())
	}
	return nil
}

// failure turns ssh's terse exit into something actionable.
//
// ssh exits 255 for its own failures and relays the remote exit code otherwise,
// so the two cases get different advice: one is about getting in, the other is
// about what happened once in.
func (s SSH) failure(err error, stderr string) error {
	msg := strings.TrimSpace(stderr)

	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 255 {
		return fmt.Errorf("connexion ssh à %s impossible.\n\n%s\n\n"+
			"pvecli n'ouvre pas de session interactive (BatchMode) : il faut une clé déjà\n"+
			"autorisée sur le nœud.\n"+
			"  ssh-copy-id %s", s.Target(), indent(msg), s.Target())
	}
	if msg != "" {
		return fmt.Errorf("le script a échoué sur %s :\n\n%s", s.Target(), indent(msg))
	}
	return fmt.Errorf("le script a échoué sur %s : %w", s.Target(), err)
}

func indent(s string) string {
	if s == "" {
		return "  (aucun message)"
	}
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}
