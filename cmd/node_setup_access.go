package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/dev-toolings/pvecli/internal/config"
	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/spf13/cobra"
)

const (
	setupUser       = "pvecli-setup@pve"
	setupRole       = "NodeSetupAPT"
	setupRebootRole = "NodeSetupReboot"
	setupCredential = "pvecli-token"
)

func lockNodeSetup(cmd *cobra.Command) (*os.File, error) {
	path, err := configPath(cmd)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".setup-lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("impossible de verrouiller la configuration de node setup : %w", err)
	}
	return lock, nil
}

func nodeSetupAccess(cmd *cobra.Command, args []string, user, fingerprint string, dryRun, reboot bool) (*pve.Client, *config.Effective, string, error) {
	ctx := cmd.Context()
	path, err := configPath(cmd)
	if err != nil {
		return nil, nil, "", err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, nil, "", err
	}
	file, err := config.Load(path)
	if err != nil {
		return nil, nil, "", err
	}
	name := file.CurrentContext
	if cmd.Flags().Changed("context") {
		name, _ = cmd.Flags().GetString("context")
	}
	if name == "" {
		name = "lab"
	}
	profile := file.Contexts[name]
	if profile == nil {
		profile = &config.Context{}
		file.Contexts[name] = profile
	}
	if !cmd.Flags().Changed("context") || file.CurrentContext == "" {
		file.CurrentContext = name
	}
	eff, err := config.Resolve(cmd.Flags(), file)
	if err != nil {
		return nil, nil, "", err
	}
	if len(args) == 1 {
		eff.Node = args[0]
	}
	if eff.Endpoint == "" && !dryRun && stdinIsTerminal() {
		_, _ = fmt.Fprint(cmd.ErrOrStderr(), "URL HTTPS de Proxmox : ")
		if _, err := fmt.Fscanln(cmd.InOrStdin(), &eff.Endpoint); err != nil {
			return nil, nil, "", fmt.Errorf("lecture de l'URL : %w", err)
		}
	}
	dir := filepath.Join(filepath.Dir(path), "setup-"+setupDigest(path, name, eff.Endpoint))
	tokenName, owned := strings.CutPrefix(profile.TokenID, setupUser+"!setup-")
	owned = owned && eff.TokenID == profile.TokenID
	if owned {
		tokenName = "setup-" + tokenName
	}
	if profile.Endpoint != "" && profile.Endpoint != eff.Endpoint {
		return nil, nil, "", fmt.Errorf("le contexte %q est déjà associé à un autre endpoint. Choisis un nouveau --context", name)
	}
	if eff.TokenID != "" && eff.TokenSecret != "" && eff.SecretErr == nil {
		if fingerprint != "" {
			if err := setupTrust(cmd, eff, fingerprint); err != nil {
				return nil, nil, "", err
			}
		}
		client, err := clientFromConfig(cmd, eff)
		if err != nil {
			return nil, nil, "", err
		}
		if err := setupNodeName(cmd, client, eff); err != nil {
			return nil, nil, "", err
		}
		if dryRun || !owned {
			return client, eff, dir, nil
		}
		aclPath := "/nodes/" + eff.Node
		permissions, err := client.Permissions(ctx, aclPath)
		if err != nil {
			return nil, nil, "", err
		}
		_, canApply := permissions[aclPath]["Sys.Modify"]
		_, canReboot := permissions[aclPath]["Sys.PowerMgmt"]
		if canApply && (!reboot || canReboot) {
			return client, eff, dir, nil
		}
	}
	if dryRun {
		return nil, eff, dir, nil
	}
	if eff.TokenID != "" && !owned {
		return nil, nil, "", &pve.AuthError{Reason: "le contexte possède déjà un jeton dont le secret ne répond pas", Hint: "Vérifie pvecli auth status ou choisis un nouveau --context."}
	}
	endpoint, err := url.Parse(eff.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || eff.Insecure {
		return nil, nil, "", fmt.Errorf("l'amorçage exige une URL HTTPS vérifiée, par exemple --endpoint https://192.0.2.10:8006")
	}
	if !owned {
		eff.TokenSecret = ""
		tokenName = "setup-" + rand.Text()
	}
	tokenID := setupUser + "!" + tokenName
	if err := setupTrust(cmd, eff, fingerprint); err != nil {
		return nil, nil, "", err
	}
	if err := verifySetupTLS(cmd, eff, endpoint); err != nil {
		return nil, nil, "", err
	}
	credential := filepath.Join(dir, setupCredential)
	if eff.TokenSecret == "" {
		if _, err := os.Lstat(credential); !errors.Is(err, os.ErrNotExist) {
			return nil, nil, "", fmt.Errorf("le secret chiffré existant ne peut pas être lu. Vérifie pvecli auth status avant de reprendre")
		}
		if err := checkSetupEncryption(cmd); err != nil {
			return nil, nil, "", err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, "", err
		}
	}
	yes, _ := cmd.Flags().GetBool("yes")
	if !yes {
		if err := confirm(cmd, "Configurer "+eff.Endpoint+" et créer son accès API local ?"); err != nil {
			return nil, nil, "", err
		}
	}
	password, err := readLoginPassword(cmd)
	if err != nil {
		return nil, nil, "", err
	}
	_, admin, err := loginClient(cmd, eff, user, password)
	if err != nil {
		return nil, nil, "", err
	}
	if err := setupNodeName(cmd, admin, eff); err != nil {
		return nil, nil, "", err
	}
	if _, err := admin.NodeStatus(ctx, eff.Node); err != nil {
		return nil, nil, "", err
	}
	profile.Endpoint, profile.Node, profile.TLS, profile.TokenID = eff.Endpoint, eff.Node, eff.TLS, tokenID
	if eff.TokenSecret == "" {
		profile.SecretSource = "command"
		profile.SecretCommand = "systemd-creds --user --name=pvecli-token decrypt " + setupShellQuote(credential) + " -"
	}
	if err := config.Save(path, file); err != nil {
		return nil, nil, "", err
	}

	roles, err := admin.Roles(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	type roleGrant struct {
		role       string
		path       string
		privileges []string
	}
	required := []roleGrant{{setupRole, "/nodes/" + eff.Node, []string{"Sys.Audit", "Sys.Modify"}}}
	if reboot {
		required = append(required, roleGrant{setupRebootRole, "/nodes/" + eff.Node, []string{"Sys.PowerMgmt"}})
	}
	for _, spec := range required {
		if index := slices.IndexFunc(roles, func(role pve.Role) bool { return role.RoleID == spec.role }); index >= 0 {
			if !slices.Equal(pve.NormalizePrivileges(roles[index].Privileges()), spec.privileges) {
				return nil, nil, "", fmt.Errorf("le rôle existant %s ne correspond pas aux privilèges attendus", spec.role)
			}
		} else if err := admin.CreateRole(ctx, spec.role, spec.privileges); err != nil {
			return nil, nil, "", err
		}
	}
	res, bootErr := admin.EnsureAutomationToken(ctx, pve.Bootstrap{
		UserID: setupUser, TokenID: tokenName, Comment: "pvecli node setup", Separated: true,
		SaveSecret: func(value string) error {
			if err := storeSetupCredential(cmd, credential, value); err != nil {
				return err
			}
			eff.TokenSecret = value
			return nil
		},
	})
	if bootErr != nil {
		if res != nil && res.TokenCreated && eff.TokenSecret == "" {
			if err := admin.DeleteToken(context.WithoutCancel(ctx), setupUser, tokenName); err != nil {
				bootErr = errors.Join(bootErr, fmt.Errorf("révocation du nouveau jeton impossible : %w", err))
			}
		}
		return nil, nil, "", bootErr
	}
	if eff.TokenSecret == "" {
		return nil, nil, "", &pve.AuthError{Reason: "le jeton existe sur Proxmox et son secret local est absent", Hint: "Révoque ce jeton dédié depuis Proxmox, puis relance node setup."}
	}
	required = append(required, roleGrant{role: "PVEAuditor", path: "/storage"})
	if reboot {
		required = append(required, roleGrant{role: "PVEAuditor", path: "/vms"})
	}
	// Grant the node's APT role last. Its effective permission then also
	// marks the preceding ACL grants as complete when resuming.
	for i := len(required) - 1; i >= 0; i-- {
		spec := required[i]
		for _, acl := range []pve.ACLChange{
			{Path: spec.path, Role: spec.role, User: setupUser, Propagate: true},
			{Path: spec.path, Role: spec.role, Token: tokenID, Propagate: true},
		} {
			if err := admin.SetACL(ctx, acl); err != nil {
				return nil, nil, "", fmt.Errorf("ACL %s sur %s incomplète. Relance node setup pour reprendre : %w", spec.role, spec.path, err)
			}
		}
	}
	eff.TokenID, eff.SecretErr = tokenID, nil
	client, err := clientFromConfig(cmd, eff)
	return client, eff, dir, err
}

func setupNodeName(cmd *cobra.Command, client *pve.Client, eff *config.Effective) error {
	if eff.Node != "" {
		return nil
	}
	nodes, err := client.Nodes(cmd.Context())
	if err != nil {
		return err
	}
	if len(nodes) != 1 {
		return fmt.Errorf("%d nœuds visibles. Indique le nœud à préparer avec --node", len(nodes))
	}
	eff.Node = nodes[0].Node
	return nil
}

func setupTrust(cmd *cobra.Command, eff *config.Effective, fingerprint string) error {
	if fingerprint == "" && (eff.TLS.Fingerprint != "" || eff.TLS.CAFile != "" || eff.TLS.ServerName != "") {
		return nil
	}
	target, err := url.Parse(eff.Endpoint)
	if err != nil {
		return err
	}
	if target.Port() == "" {
		target.Host = net.JoinHostPort(target.Hostname(), "443")
	}
	cert, err := pve.FetchCertificate(cmd.Context(), target.String())
	if err != nil {
		return err
	}
	got := pve.Fingerprint(cert)
	if eff.TLS.Fingerprint != "" && normalize(eff.TLS.Fingerprint) != normalize(got) {
		return fmt.Errorf("le certificat présenté ne correspond pas à l'empreinte déjà enregistrée")
	}
	if fingerprint != "" {
		if normalize(fingerprint) != normalize(got) {
			return fmt.Errorf("le certificat présenté ne correspond pas à --fingerprint")
		}
	} else {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Certificat présenté par %s : %s\n", eff.Endpoint, got)
		if err := confirm(cmd, "Après comparaison avec la console Proxmox, épingler cette empreinte ?"); err != nil {
			return fmt.Errorf("épingle l'empreinte vérifiée avec --fingerprint en mode non interactif : %w", err)
		}
	}
	eff.TLS.Fingerprint = got
	return nil
}

func verifySetupTLS(cmd *cobra.Command, eff *config.Effective, endpoint *url.URL) error {
	host, port := endpoint.Hostname(), endpoint.Port()
	if port == "" {
		port = "443"
	}
	cfg, err := pve.ClientTLSConfig(pve.TrustOptions{
		Fingerprint: eff.TLS.Fingerprint, CAFile: eff.TLS.CAFile, ServerName: eff.TLS.ServerName,
	}, host)
	if err != nil {
		return err
	}
	timeout, _ := cmd.Flags().GetDuration("timeout")
	dialer := tls.Dialer{Config: cfg, NetDialer: &net.Dialer{Timeout: timeout}}
	conn, err := dialer.DialContext(cmd.Context(), "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return fmt.Errorf("vérification TLS de %s : %w", host, err)
	}
	return conn.Close()
}

func setupDigest(values ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(values, "\x00"))))
}

func setupShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func setupCrypt(cmd *cobra.Command, operation string, input []byte) ([]byte, error) {
	args := []string{"--user", "--name=" + setupCredential}
	if operation == "encrypt" {
		args = append(args, "--with-key=host")
	}
	proc := exec.CommandContext(cmd.Context(), "systemd-creds", append(args, operation, "-", "-")...)
	proc.Stdin = bytes.NewReader(input)
	// The tool reads the input on stdin. Never include its output in errors.
	out, err := proc.Output()
	if err != nil {
		return nil, fmt.Errorf("systemd-creds %s : %w", operation, err)
	}
	return out, nil
}

func checkSetupEncryption(cmd *cobra.Command) error {
	probe := []byte("pvecli setup")
	encrypted, err := setupCrypt(cmd, "encrypt", probe)
	if err != nil {
		return fmt.Errorf("l'amorçage requiert systemd-creds avec le chiffrement utilisateur : %w", err)
	}
	value, err := setupCrypt(cmd, "decrypt", encrypted)
	if err != nil || !bytes.Equal(value, probe) {
		return fmt.Errorf("le chiffrement local du jeton ne peut pas être vérifié")
	}
	return nil
}

func storeSetupCredential(cmd *cobra.Command, path, value string) error {
	encrypted, err := setupCrypt(cmd, "encrypt", []byte(value))
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".pvecli-credential-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(encrypted)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Link(file.Name(), path)
}
