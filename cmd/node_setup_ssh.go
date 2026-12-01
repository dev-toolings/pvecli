package cmd

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dev-toolings/pvecli/internal/nag"
	"github.com/spf13/cobra"
)

func setupSSHIdentity(ssh nag.SSH) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "pvecli-"+setupDigest(ssh.Host, ssh.User)[:20], "id_ed25519"), nil
}

func setupSSHNodeGuard(node string) string {
	return "set -eu\nif [ \"$(hostname -s)\" != " + setupShellQuote(node) +
		" ]; then echo 'Le nœud SSH ne correspond pas au nœud API. Vérifie --ssh-host.' >&2; exit 1; fi\n"
}

func setupSSHInstallScript(node, key string) string {
	return setupSSHNodeGuard(node) + "umask 077\n" +
		"mkdir -p \"$HOME/.ssh\"\nfile=\"$HOME/.ssh/authorized_keys\"\n" +
		"key=" + setupShellQuote(key) + "\n" +
		"if [ -e \"$file\" ]; then\n" +
		"    if grep -Fqx -- \"$key\" \"$file\"; then exit 0; else rc=$?; [ \"$rc\" -eq 1 ] || exit \"$rc\"; fi\n" +
		"fi\nprintf '\\n%s\\n' \"$key\" >> \"$file\"\n"
}

func prepareSetupSSH(cmd *cobra.Command, ssh nag.SSH, node string) (nag.SSH, error) {
	identity, err := setupSSHIdentity(ssh)
	if err != nil {
		return ssh, err
	}
	ssh.Identity, ssh.IdentitiesOnly = identity, true
	ctx, stderr := cmd.Context(), cmd.ErrOrStderr()
	if _, err := os.Lstat(identity); os.IsNotExist(err) {
		if !stdinIsTerminal() {
			return ssh, fmt.Errorf("--setup-ssh requiert un terminal pour générer la clé")
		}
		if err := os.MkdirAll(filepath.Dir(identity), 0o700); err != nil {
			return ssh, err
		}
		if _, err := os.Lstat(identity + ".pub"); !os.IsNotExist(err) {
			return ssh, fmt.Errorf("la clé SSH publique existe sans clé privée utilisable : %s.pub", identity)
		}
		scratch, err := os.MkdirTemp(filepath.Dir(identity), ".generation-*")
		if err != nil {
			return ssh, err
		}
		defer func() {
			_ = os.Remove(filepath.Join(scratch, "key"))
			_ = os.Remove(filepath.Join(scratch, "key.pub"))
			_ = os.Remove(scratch)
		}()
		staged := filepath.Join(scratch, "key")
		keygen := exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-f", staged, "-C", "pvecli")
		keygen.Stdin, keygen.Stdout, keygen.Stderr = cmd.InOrStdin(), stderr, stderr
		if err := keygen.Run(); err != nil {
			return ssh, fmt.Errorf("génération de la clé SSH : %w", err)
		}
		if err := os.Link(staged, identity); err != nil {
			return ssh, err
		}
		if err := os.Link(staged+".pub", identity+".pub"); err != nil {
			return ssh, err
		}
	} else if err != nil {
		return ssh, err
	}
	if _, err := os.Stat(identity + ".pub"); os.IsNotExist(err) {
		keygen := exec.CommandContext(ctx, "ssh-keygen", "-y", "-f", identity)
		keygen.Stdin, keygen.Stderr = cmd.InOrStdin(), stderr
		public, err := keygen.Output()
		if err != nil {
			return ssh, fmt.Errorf("relecture de la clé publique : %w", err)
		}
		file, err := os.OpenFile(identity+".pub", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return ssh, err
		}
		_, err = file.Write(public)
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			_ = os.Remove(identity + ".pub")
			return ssh, fmt.Errorf("écriture de la clé publique : %v %v", err, closeErr)
		}
	}
	public, fingerprint, err := setupSSHPublic(identity)
	if err != nil {
		return ssh, err
	}
	probe := setupSSHNodeGuard(node)
	if err := ssh.VerifyIdentity(ctx, probe, fingerprint); err != nil {
		if !stdinIsTerminal() {
			return ssh, fmt.Errorf("clé dédiée inutilisable. Relance --setup-ssh dans un terminal : %w", err)
		}
		if os.Getenv("SSH_AUTH_SOCK") != "" {
			add := exec.CommandContext(ctx, "ssh-add", identity)
			add.Stdin, add.Stdout, add.Stderr = cmd.InOrStdin(), io.Discard, stderr
			_ = add.Run()
		}
		_, _ = fmt.Fprintf(stderr, "Autorisation de la clé publique sur %s. OpenSSH peut demander une authentification.\n", ssh.Target())
		install := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=no", "-o", "StrictHostKeyChecking=ask",
			"-o", "ConnectTimeout=10", "--", ssh.Target(), "sh", "-c",
			setupShellQuote(setupSSHInstallScript(node, public)))
		install.Stdin, install.Stdout, install.Stderr = cmd.InOrStdin(), stderr, stderr
		if err := install.Run(); err != nil {
			return ssh, fmt.Errorf("autorisation SSH échouée : %w", err)
		}
		if err := ssh.VerifyIdentity(ctx, probe, fingerprint); err != nil {
			return ssh, fmt.Errorf("test de la clé dédiée échoué. Si elle est protégée par une phrase secrète, charge-la avec ssh-add %s : %w", identity, err)
		}
	}
	if err := os.WriteFile(identity+".ready", nil, 0o600); err != nil {
		return ssh, err
	}
	_, _ = fmt.Fprintf(stderr, "Clé SSH vérifiée pour %s.\n", ssh.Target())
	return ssh, nil
}

func verifySetupSSH(cmd *cobra.Command, ssh nag.SSH, node string) error {
	_, fingerprint, err := setupSSHPublic(ssh.Identity)
	if err != nil {
		return err
	}
	return ssh.VerifyIdentity(cmd.Context(), setupSSHNodeGuard(node), fingerprint)
}

func setupSSHPublic(identity string) (string, string, error) {
	raw, err := os.ReadFile(identity + ".pub")
	if err != nil {
		return "", "", fmt.Errorf("lecture de la clé publique : %w", err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 || fields[0] != "ssh-ed25519" {
		return "", "", fmt.Errorf("clé publique Ed25519 illisible : %s.pub", identity)
	}
	material, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return "", "", fmt.Errorf("lecture de l'empreinte SSH : %w", err)
	}
	sum := sha256.Sum256(material)
	return strings.Join(fields[:2], " ") + " pvecli", "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}
