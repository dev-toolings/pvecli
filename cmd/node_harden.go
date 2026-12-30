package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dev-toolings/pvecli/internal/nag"
	"github.com/dev-toolings/pvecli/internal/output"
	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/service"
)

const (
	hardenUnit    = "pvecli-harden-rollback"
	hardenDropIn  = "/etc/ssh/sshd_config.d/00-pvecli.conf"
	hardenDelay   = 180 * time.Second
	hardenIPSet   = "management"
	hardenFwPath  = "/cluster/firewall/options"
	hardenComment = "pvecli node harden"
)

// hardenState est ce que le nœud dit de lui-même, lu par SSH.
type hardenState struct {
	FwEnabled  bool     `json:"firewall_enabled"`
	PolicyIn   string   `json:"policy_in"`
	HostFwOff  bool     `json:"host_firewall_off"`
	Nftables   bool     `json:"nftables"`
	HasIPSet   bool     `json:"has_management_ipset"`
	Management []string `json:"management"`
	Cluster    bool     `json:"cluster"`
	Pending    bool     `json:"rollback_pending"`
	Guests     []string `json:"filtered_guests"`
	Listening  []string `json:"listening"`
	Password   string   `json:"password_authentication"`
	Kbd        string   `json:"kbd_interactive_authentication"`
	RootLogin  string   `json:"permit_root_login"`
}

// fwHardened : actif, et rien n'entre sans règle. PVE refuse par défaut quand
// policy_in est absente.
func (s hardenState) fwHardened() bool { return s.FwEnabled && s.PolicyIn != "ACCEPT" }

func (s hardenState) sshHardened() bool {
	return s.Password == "no" && s.Kbd == "no" && s.RootLogin != "yes"
}

func newNodeHardenCmd() *cobra.Command {
	var allow []string
	c := &cobra.Command{
		Use:   "harden [node]",
		Short: "Active le firewall et ferme SSH aux mots de passe, avec retour arrière",
		Long: `Durcit un nœud Proxmox autonome, par SSH :

  · active le firewall datacenter, entrées refusées par défaut ;
  · n'accepte plus que les clés en SSH (root compris).

PVE laisse passer d'office le réseau local du nœud et l'IPSet « management »
vers l'interface web (8006), SSH (22) et les consoles. Si tu passes par un VPN
ou un autre réseau, ajoute-le avec --allow :

  pvecli node harden --allow 10.8.0.0/24

SI L'ACCÈS SE PERD. Un retour arrière est armé SUR LE NŒUD avant tout
changement. pvecli rouvre ensuite une connexion API et une connexion SSH
neuves. Si les deux passent, il désarme le retour arrière. Sinon, le nœud
revient seul à son état précédent en 3 minutes. Les adresses ajoutées à
« management » restent.

Les guests dont le firewall est déjà activé commencent à filtrer en même temps
que le nœud. Le plan les nomme, avec les ports de l'hôte qui se ferment.

LIMITES. Pas de cluster à plusieurs nœuds, pas de backend nftables. La double
authentification reste à activer dans l'interface web (« node audit » la vérifie).

--dry-run lit le nœud et affiche le script, sans rien changer.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error { return runNodeHarden(cmd, args, allow) },
	}
	c.Flags().StringSliceVar(&allow, "allow", nil, "IP ou CIDR à ajouter à l'IPSet « management » (répétable)")
	c.Flags().String("ssh-host", "", "hôte SSH du nœud (défaut : l'hôte de l'endpoint)")
	c.Flags().String("ssh-user", "root", "utilisateur SSH : root est requis")
	addWriteFlags(c)
	addRenderFlags(c)
	return c
}

func runNodeHarden(cmd *cobra.Command, args, allow []string) error {
	opts, err := renderOptions(cmd)
	if err != nil {
		return err
	}
	wanted, err := hardenNetworks(allow)
	if err != nil {
		return err
	}
	node, err := targetNode(cmd, args)
	if err != nil {
		return err
	}
	ssh, err := nagSSH(cmd)
	if err != nil {
		return err
	}
	if err := ssh.Look(); err != nil {
		return err
	}
	client, err := newClient(cmd)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	// L'accès doit marcher AVANT, sinon un échec après ne prouverait rien.
	if _, err := client.Version(ctx); err != nil {
		return err
	}
	before, err := readHardenState(ctx, ssh, node)
	if err != nil {
		return err
	}
	if err := before.refuse(); err != nil {
		return err
	}

	missing := slices.DeleteFunc(wanted, func(n string) bool { return slices.Contains(before.Management, n) })
	if before.fwHardened() && before.sshHardened() && len(missing) == 0 {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s est déjà durci, rien à faire.\n", node)
		return renderHarden(cmd, opts, node, before)
	}

	script := hardenScript(node, before, missing)
	rollback := fmt.Sprintf("automatique après %s si l'accès se perd", hardenDelay)
	if hardenUndoCommands(before) == "" {
		rollback = "pvecli fw ipset del " + hardenIPSet + " <cidr>"
	}
	after := before
	_, err = newRunner(cmd, client).Run(ctx, service.Mutation{
		Target:      node,
		Destructive: true,
		Plan: service.Plan{
			Node: node, Method: "SSH", Path: ssh.Target() + " sh -s",
			Effect:   hardenEffect(before, missing),
			Rollback: rollback,
			Verify:   "nouvelle connexion API, nouvelle connexion SSH par clé, puis relecture du nœud",
		},
		PreRead: func(context.Context) (service.State, error) { return service.State{Exists: true}, nil },
		Write: func(ctx context.Context) (string, error) {
			if err := ssh.Run(ctx, script, cmd.ErrOrStderr(), nil); err != nil {
				return "", hardenUndo(ctx, ssh, node, err)
			}
			// Un client neuf : l'ancien peut garder une connexion déjà établie,
			// que le firewall laisse vivre.
			fresh, err := newClient(cmd)
			if err == nil {
				_, err = fresh.Version(ctx)
			}
			if err != nil {
				return "", hardenUndo(ctx, ssh, node, fmt.Errorf("l'API ne répond plus après le changement : %w", err))
			}
			if err := ssh.RunFresh(ctx, hardenDisarmScript(node), nil); err != nil {
				return "", hardenUndo(ctx, ssh, node, fmt.Errorf("SSH ne répond plus après le changement : %w", err))
			}
			return "", nil
		},
		PostRead: func(ctx context.Context) (service.State, error) {
			after, err = readHardenState(ctx, ssh, node)
			if err == nil && (!after.fwHardened() || !after.sshHardened()) {
				err = fmt.Errorf("la relecture de %s ne montre pas l'état demandé : le retour arrière a pu s'exécuter. Relance la commande", node)
			}
			return service.State{Exists: true}, err
		},
	})
	if err != nil {
		return err
	}
	if dryRun, _ := cmd.Flags().GetBool("dry-run"); dryRun {
		_, err := fmt.Fprint(cmd.OutOrStdout(), script)
		return err
	}
	return renderHarden(cmd, opts, node, after)
}

// refuse nomme les cas où le retour arrière ou la preuve ne tiendraient pas.
func (s hardenState) refuse() error {
	switch {
	case s.Pending:
		return fmt.Errorf("un retour arrière est encore armé sur le nœud. Attends 3 minutes, puis relance")
	case s.Cluster:
		return fmt.Errorf("ce nœud fait partie d'un cluster : le firewall datacenter s'activerait sur tous les nœuds, et un seul serait vérifié. Rien n'a été changé")
	case s.Nftables:
		return fmt.Errorf("ce nœud utilise le backend nftables, que « node harden » ne sait pas vérifier. Rien n'a été changé")
	case s.HostFwOff:
		return fmt.Errorf("le firewall de l'hôte est désactivé à la main (nœud → Firewall → Options) : l'activer au datacenter ne filtrerait pas l'hôte. Réactive-le d'abord")
	}
	return nil
}

// hardenNetworks valide --allow. Ce qui sort d'ici entre dans un script.
func hardenNetworks(allow []string) ([]string, error) {
	var out []string
	for _, raw := range allow {
		n, ok := canonicalNetwork(raw)
		if !ok {
			return nil, &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("--allow %q : attendu une IP ou un CIDR", raw)}
		}
		if strings.HasSuffix(n, "/0") {
			return nil, &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("--allow %s ouvrirait l'administration du nœud à tous", raw)}
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// canonicalNetwork donne une écriture unique : 10.8.0.1/24 et 10.8.0.0/24, ou
// 10.8.0.1 et 10.8.0.1/32, désignent la même chose.
func canonicalNetwork(raw string) (string, bool) {
	if a, err := netip.ParseAddr(raw); err == nil && a.Zone() == "" {
		return a.String(), true
	}
	p, err := netip.ParsePrefix(raw)
	if err != nil {
		return "", false
	}
	if p.IsSingleIP() {
		return p.Addr().String(), true
	}
	return p.Masked().String(), true
}

func hardenHeader(node string) string {
	return setupSSHNodeGuard(node) +
		"PATH=\"$PATH:/usr/sbin:/sbin\"\n" +
		"if [ \"$(id -u)\" -ne 0 ]; then echo 'root est requis sur le nœud.' >&2; exit 1; fi\n"
}

func hardenInspectScript(node string) string {
	return hardenHeader(node) + `json='--output-format json'
v=$(pvesh get ` + hardenFwPath + ` $json); printf 'cluster_options=%s\n' "$v"
v=$(pvesh get /nodes/` + node + `/firewall/options $json); printf 'node_options=%s\n' "$v"
if v=$(pvesh get /cluster/firewall/ipset/` + hardenIPSet + ` $json 2>/dev/null); then printf 'management=%s\n' "$v"; fi
if [ -e /etc/pve/corosync.conf ]; then echo cluster=1; fi
if systemctl is-active --quiet ` + hardenUnit + `.timer; then echo pending=1; fi
for f in /etc/pve/firewall/[0-9]*.fw; do
    [ -e "$f" ] || continue
    if grep -Eqi '^enable:[[:space:]]*1' "$f"; then f=${f##*/}; echo "guest=${f%.fw}"; fi
done
v=$(ss -Hltn); printf '%s\n' "$v" | while read -r _ _ _ addr _; do echo "port=$addr"; done
v=$(sshd -T); printf '%s\n' "$v" | sed -n 's/^\(passwordauthentication\|kbdinteractiveauthentication\|permitrootlogin\) /&=/p' | sed 's/ =/=/'
`
}

func readHardenState(ctx context.Context, ssh nag.SSH, node string) (hardenState, error) {
	var out bytes.Buffer
	if err := ssh.RunFresh(ctx, hardenInspectScript(node), &out); err != nil {
		return hardenState{}, err
	}
	return parseHardenState(out.String())
}

func parseHardenState(raw string) (hardenState, error) {
	var s hardenState
	seen := map[string]bool{}
	for line := range strings.Lines(raw) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		seen[key] = true
		switch key {
		case "cluster_options", "node_options":
			var o pve.GuestConfig
			if err := json.Unmarshal([]byte(value), &o); err != nil {
				return s, fmt.Errorf("lecture de %s : %w", key, err)
			}
			if key == "cluster_options" {
				s.FwEnabled = o.String("enable") != "" && o.String("enable") != "0"
				s.PolicyIn = o.String("policy_in")
			} else {
				s.HostFwOff = o.String("enable") == "0"
				s.Nftables = o.String("nftables") == "1"
			}
		case "management":
			var entries []pve.IPSetEntry
			if err := json.Unmarshal([]byte(value), &entries); err != nil {
				return s, fmt.Errorf("lecture de l'IPSet %s : %w", hardenIPSet, err)
			}
			s.HasIPSet = true
			for _, e := range entries {
				if n, ok := canonicalNetwork(e.CIDR); ok && e.Nomatch == 0 {
					s.Management = append(s.Management, n)
				}
			}
		case "cluster":
			s.Cluster = true
		case "pending":
			s.Pending = true
		case "guest":
			s.Guests = append(s.Guests, value)
		case "port":
			if p, ok := closedPort(value); ok && !slices.Contains(s.Listening, p) {
				s.Listening = append(s.Listening, p)
			}
		case "passwordauthentication":
			s.Password = value
		case "kbdinteractiveauthentication":
			s.Kbd = value
		case "permitrootlogin":
			s.RootLogin = value
		}
	}
	// Une lecture incomplète ne doit pas passer pour « rien à signaler ».
	for _, key := range []string{"cluster_options", "node_options", "passwordauthentication", "kbdinteractiveauthentication", "permitrootlogin"} {
		if !seen[key] {
			return s, fmt.Errorf("lecture incomplète du nœud : %s absent", key)
		}
	}
	return s, nil
}

// closedPort rend le port d'une écoute que PVE n'ouvre pas d'office au réseau
// d'administration. Les écoutes locales ne sont pas concernées.
func closedPort(addr string) (string, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", false
	}
	host, _, _ = strings.Cut(host, "%")
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().IsLoopback() {
		return "", false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n == 22 || n == 8006 || n == 3128 || (n >= 5900 && n <= 5999) {
		return "", false
	}
	return port, true
}

func hardenEffect(s hardenState, missing []string) string {
	var parts []string
	if len(missing) != 0 {
		parts = append(parts, "« "+hardenIPSet+" » reçoit "+strings.Join(missing, ", "))
	}
	if !s.fwHardened() {
		parts = append(parts, "firewall datacenter actif, entrées refusées par défaut")
		if len(s.Listening) != 0 {
			parts = append(parts, "ports de l'hôte fermés sauf règle existante : "+strings.Join(s.Listening, ", "))
		}
		if len(s.Guests) != 0 && !s.FwEnabled {
			parts = append(parts, "guests qui commencent à filtrer : "+strings.Join(s.Guests, ", "))
		}
	}
	if !s.sshHardened() {
		parts = append(parts, "SSH par clé uniquement, pour tous les comptes")
	}
	return strings.Join(parts, "\n           ")
}

// hardenUndoCommands remet ce que hardenScript change, et rien d'autre. Chaque
// commande est tentée même si la précédente échoue.
func hardenUndoCommands(s hardenState) string {
	var undo []string
	if !s.fwHardened() {
		cmd := "pvesh set " + hardenFwPath + " --enable 0"
		if s.FwEnabled {
			cmd = "pvesh set " + hardenFwPath + " --enable 1"
		}
		if s.PolicyIn != "" {
			cmd += " --policy_in " + s.PolicyIn
		} else {
			cmd += " --delete policy_in"
		}
		undo = append(undo, cmd)
	}
	if !s.sshHardened() {
		undo = append(undo, "rm -f "+hardenDropIn, "systemctl reload ssh")
	}
	return strings.Join(undo, "; ")
}

func hardenScript(node string, s hardenState, missing []string) string {
	var b strings.Builder
	b.WriteString(hardenHeader(node))
	if undo := hardenUndoCommands(s); undo != "" {
		fmt.Fprintf(&b, "systemd-run --quiet --collect --unit=%s --on-active=%d --timer-property=AccuracySec=1s --property=Type=oneshot /bin/sh -c %s\n",
			hardenUnit, int(hardenDelay.Seconds()), setupShellQuote(undo))
	}
	if len(missing) != 0 && !s.HasIPSet {
		fmt.Fprintf(&b, "pvesh create /cluster/firewall/ipset --name %s --comment '%s'\n", hardenIPSet, hardenComment)
	}
	for _, n := range missing {
		fmt.Fprintf(&b, "pvesh create /cluster/firewall/ipset/%s --cidr %s --comment '%s'\n", hardenIPSet, n, hardenComment)
	}
	if !s.sshHardened() {
		// 00- : sshd garde la PREMIÈRE valeur lue. La valeur effective est
		// vérifiée avant le rechargement, un autre fichier pouvant l'emporter.
		b.WriteString(`mkdir -p /etc/ssh/sshd_config.d
cat > ` + hardenDropIn + ` <<'EOF'
# ` + hardenComment + `
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
EOF
effective=$(sshd -T)
for want in 'passwordauthentication no' 'kbdinteractiveauthentication no'; do
    printf '%s\n' "$effective" | grep -Fqx "$want" || { echo "sshd garde une autre valeur que « $want » : un autre fichier de configuration l'emporte." >&2; exit 1; }
done
if printf '%s\n' "$effective" | grep -Fqx 'permitrootlogin yes'; then echo 'sshd garde « PermitRootLogin yes » : un autre fichier de configuration l'\''emporte.' >&2; exit 1; fi
systemctl reload ssh
`)
	}
	if !s.fwHardened() {
		b.WriteString("pvesh set " + hardenFwPath + ` --enable 1 --policy_in DROP
i=0
while :; do
    status=$(pve-firewall status)
    case "$status" in *'pending changes'*) ;; *enabled/running*) break ;; esac
    i=$((i + 1))
    if [ "$i" -ge 30 ]; then echo "Le firewall n'est pas appliqué : $status" >&2; exit 1; fi
    sleep 2
done
`)
	}
	return b.String()
}

func hardenDisarmScript(node string) string {
	return hardenHeader(node) +
		"if systemctl is-active --quiet " + hardenUnit + ".timer; then systemctl stop " + hardenUnit + ".timer; fi\n"
}

// hardenUndo avance le retour arrière si le nœud répond encore. Sinon la
// minuterie du nœud s'en charge.
func hardenUndo(ctx context.Context, ssh nag.SSH, node string, cause error) error {
	script := hardenHeader(node) +
		"systemctl is-active --quiet " + hardenUnit + ".timer || exit 0\n" +
		"systemctl start " + hardenUnit + ".service\n" +
		"if systemctl is-active --quiet " + hardenUnit + ".timer; then systemctl stop " + hardenUnit + ".timer; fi\n"
	if err := ssh.RunFresh(ctx, script, nil); err != nil {
		return fmt.Errorf("%w\n\nLe nœud revient seul à son état précédent en 3 minutes au plus.\n"+
			"Si tu passes par un autre réseau que celui du nœud, relance ensuite avec --allow <réseau>", cause)
	}
	return fmt.Errorf("%w\n\nLe retour arrière a été lancé. Vérifie l'état avec « pvecli node harden %s --dry-run »", cause, node)
}

func renderHarden(cmd *cobra.Command, opts output.Options, node string, s hardenState) error {
	policy := s.PolicyIn
	if policy == "" {
		policy = "DROP (défaut)"
	}
	return output.Render(cmd.OutOrStdout(), opts, s, output.Rows{
		Headers: []string{"CHAMP", "VALEUR"},
		Cells: [][]string{
			{"nœud", node},
			{"firewall datacenter", onOff(s.FwEnabled) + ", entrées : " + policy},
			{"réseaux ajoutés", orDash(strings.Join(s.Management, ", "))},
			{"SSH par mot de passe", s.Password},
			{"SSH root", s.RootLogin},
		},
	})
}
