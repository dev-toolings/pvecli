package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/dev-toolings/pvecli/internal/output"
	"github.com/dev-toolings/pvecli/internal/pve"
)

const (
	auditOK      = "ok"
	auditAlert   = "alerte"
	auditUnknown = "inconnu"
)

// auditCheck est un point vérifié. « inconnu » n'est jamais présenté comme bon.
type auditCheck struct {
	Check  string `json:"check"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

func newNodeAuditCmd() *cobra.Command {
	var withSSH bool
	c := &cobra.Command{
		Use:   "audit [node]",
		Short: "Vérifie la sécurité du nœud, sans rien modifier",
		Long: `Vérifie la sécurité du nœud, en lecture seule : firewall du datacenter, de
l'hôte et des guests en marche, seconds facteurs, jetons, sauvegardes, mises à
jour. --ssh vérifie aussi que SSH refuse les mots de passe.

ÉTAT vaut « ok », « alerte » ou « inconnu ». Un point que le jeton ne peut pas
lire est « inconnu », jamais « ok ». Le rôle PVEAuditor sur « / » suffit à la
plupart des lectures.

La commande sort en 0 même avec des alertes : c'est un constat, pas un échec.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts, err := renderOptions(cmd)
			if err != nil {
				return err
			}
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			node, err := targetNode(cmd, args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			// PVE filtre les listes selon les droits, sans erreur : un jeton
			// limité verrait « aucun problème » là où il ne voit rien.
			perms, err := client.Permissions(ctx, "/")
			if err != nil {
				return err
			}
			checks := auditNode(ctx, client, node, perms["/"])
			checks = append(checks, auditSSH(cmd, node, withSSH))

			rows := output.Rows{Headers: []string{"POINT", "ÉTAT", "DÉTAIL", "CORRECTION"}}
			for _, k := range checks {
				rows.Cells = append(rows.Cells, []string{k.Check, k.State, k.Detail, orDash(k.Fix)})
			}
			return output.Render(cmd.OutOrStdout(), opts, checks, rows)
		},
	}
	c.Flags().BoolVar(&withSSH, "ssh", false, "vérifie aussi la configuration SSH, par une connexion root")
	c.Flags().String("ssh-host", "", "hôte SSH du nœud (défaut : l'hôte de l'endpoint)")
	c.Flags().String("ssh-user", "root", "utilisateur SSH")
	addRenderFlags(c)
	return c
}

// unknown rend un point illisible, avec la première ligne de l'erreur.
func unknown(name string, err error) auditCheck {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return auditCheck{Check: name, State: auditUnknown, Detail: line}
}

func auditNode(ctx context.Context, client *pve.Client, node string, privs map[string]int) []auditCheck {
	// guarded ne lance une lecture que si le jeton en verrait tout le résultat.
	guarded := func(name string, needs []string, read func() auditCheck) auditCheck {
		for _, p := range needs {
			if _, ok := privs[p]; !ok {
				return auditCheck{name, auditUnknown, "le jeton n'a pas " + p + " sur /", "donner PVEAuditor sur / au jeton"}
			}
		}
		k := read()
		k.Check = name
		return k
	}
	sys, guests := []string{"Sys.Audit"}, []string{"Sys.Audit", "VM.Audit"}
	return []auditCheck{
		guarded("firewall datacenter", sys, func() auditCheck {
			o, err := client.ClusterFwOptions(ctx)
			switch {
			case err != nil:
				return unknown("", err)
			case o.Enable == 0:
				return auditCheck{"", auditAlert, "inactif : aucune règle ne filtre", "pvecli node harden"}
			case o.PolicyIn == "ACCEPT":
				return auditCheck{"", auditAlert, "actif, mais accepte tout par défaut", "pvecli node harden"}
			}
			return auditCheck{State: auditOK, Detail: "actif, entrées refusées par défaut"}
		}),
		guarded("firewall de l'hôte", sys, func() auditCheck {
			on, err := client.NodeFirewallEnabled(ctx, node)
			switch {
			case err != nil:
				return unknown("", err)
			case !on:
				return auditCheck{"", auditAlert, "désactivé sur ce nœud", "nœud → Firewall → Options"}
			}
			return auditCheck{State: auditOK, Detail: "non désactivé"}
		}),
		guarded("firewall des guests", guests, func() auditCheck { return auditGuests(ctx, client, node) }),
		guarded("second facteur", sys, func() auditCheck { return auditTFA(ctx, client) }),
		guarded("jetons", sys, func() auditCheck { return auditTokens(ctx, client) }),
		guarded("sauvegardes", guests, func() auditCheck { return auditBackups(ctx, client) }),
		guarded("mises à jour", sys, func() auditCheck {
			rep, err := assessNode(ctx, client, node)
			switch {
			case err != nil:
				return unknown("", err)
			case rep.UpdatesAvailable():
				return auditCheck{"", auditAlert, rep.Verdict(), "pvecli node upgrade"}
			case rep.RebootRequired():
				return auditCheck{"", auditAlert, rep.Verdict(), "pvecli node reboot"}
			case rep.Partial:
				return auditCheck{State: auditUnknown, Detail: "liste partielle : le jeton n'a pas Sys.Modify sur le nœud"}
			}
			return auditCheck{State: auditOK, Detail: rep.Verdict()}
		}),
	}
}

func auditGuests(ctx context.Context, client *pve.Client, node string) auditCheck {
	vms, err := client.VMs(ctx, node)
	if err != nil {
		return unknown("", err)
	}
	cts, err := client.Containers(ctx, node)
	if err != nil {
		return unknown("", err)
	}
	var open []string
	running := 0
	for _, g := range append(vms, cts...) {
		if g.Status != "running" {
			continue
		}
		running++
		o, err := client.GuestFwOptions(ctx, node, g.Type, g.VMID)
		if err != nil {
			return unknown("", err)
		}
		cfg, err := client.GuestConfig(ctx, node, g.Type, g.VMID)
		if err != nil {
			return unknown("", err)
		}
		if o.Enable == 0 || o.PolicyIn == "ACCEPT" || len(pve.UnfilteredNICs(cfg)) != 0 {
			open = append(open, fmt.Sprintf("%s %d", cliGroup(g.Type), g.VMID))
		}
	}
	if len(open) != 0 {
		return auditCheck{"", auditAlert, "non filtrés : " + strings.Join(open, ", "), "pvecli vm|lxc firewall allow, puis enable"}
	}
	return auditCheck{State: auditOK, Detail: fmt.Sprintf("%d guest(s) en marche, filtrage activé sur tous", running)}
}

func auditTFA(ctx context.Context, client *pve.Client) auditCheck {
	users, err := client.Users(ctx)
	if err != nil {
		return unknown("", err)
	}
	tfa, err := client.TFA(ctx)
	if err != nil {
		return unknown("", err)
	}
	has := map[string]bool{}
	for _, u := range tfa {
		has[u.UserID] = u.HasFactor()
	}
	var without []string
	for _, u := range users {
		if activeUser(u) && !has[u.UserID] {
			without = append(without, u.UserID)
		}
	}
	if len(without) != 0 {
		return auditCheck{"", auditAlert, "aucun visible pour " + strings.Join(without, ", ") + " (sans objet pour un compte sans mot de passe)", "Datacenter → Permissions → Two Factor"}
	}
	return auditCheck{State: auditOK, Detail: "présent sur tous les comptes actifs"}
}

func activeUser(u pve.User) bool {
	return u.Enable != 0 && (u.Expire == 0 || u.Expire > time.Now().Unix())
}

func auditTokens(ctx context.Context, client *pve.Client) auditCheck {
	users, err := client.Users(ctx)
	if err != nil {
		return unknown("", err)
	}
	var wide []string
	for _, u := range users {
		if !activeUser(u) {
			continue
		}
		tokens, err := client.Tokens(ctx, u.UserID)
		if err != nil {
			return unknown("", err)
		}
		for _, t := range tokens {
			if t.PrivSep == 0 {
				wide = append(wide, u.UserID+"!"+t.TokenID+" (tous les droits du compte)")
			}
		}
	}
	acl, err := client.ACL(ctx)
	if err != nil {
		return unknown("", err)
	}
	for _, e := range acl {
		if e.Type == "token" && e.RoleID == "Administrator" && e.Path == "/" {
			wide = append(wide, e.UGID+" (Administrator sur /)")
		}
	}
	if len(wide) != 0 {
		return auditCheck{"", auditAlert, "droits trop larges : " + strings.Join(wide, ", "), "pvecli access token create, puis rm de l'ancien"}
	}
	return auditCheck{State: auditOK, Detail: "droits séparés, aucun Administrator sur /"}
}

func auditBackups(ctx context.Context, client *pve.Client) auditCheck {
	jobs, err := client.BackupJobs(ctx)
	if err != nil {
		return unknown("", err)
	}
	active := 0
	for _, j := range jobs {
		if j.IsEnabled() {
			active++
		}
	}
	if active == 0 {
		return auditCheck{"", auditAlert, "aucun job planifié actif", "pvecli backup job create"}
	}
	left, err := client.NotBackedUp(ctx)
	if err != nil {
		return unknown("", err)
	}
	if len(left) != 0 {
		var names []string
		for _, g := range left {
			names = append(names, fmt.Sprintf("%s %d", cliGroup(g.Type), g.VMID))
		}
		return auditCheck{"", auditAlert, "hors de tout job : " + strings.Join(names, ", "), "pvecli backup job set"}
	}
	if active != len(jobs) {
		return auditCheck{"", auditAlert, fmt.Sprintf("%d job(s) désactivé(s) : les guests qu'ils couvrent ne sont pas sauvegardés", len(jobs)-active), "pvecli backup job ls"}
	}
	return auditCheck{State: auditOK, Detail: "tous les guests sont dans un job actif"}
}

func auditSSH(cmd *cobra.Command, node string, enabled bool) auditCheck {
	const name = "SSH par mot de passe"
	if !enabled {
		return auditCheck{name, auditUnknown, "non vérifié", "relancer avec --ssh"}
	}
	ssh, err := nagSSH(cmd)
	if err != nil {
		return unknown(name, err)
	}
	s, err := readHardenState(cmd.Context(), ssh, node)
	if err != nil {
		return unknown(name, err)
	}
	if !s.sshHardened() {
		return auditCheck{name, auditAlert, "accepté (PasswordAuthentication " + s.Password + ", clavier " + s.Kbd + ", root " + s.RootLogin + ")", "pvecli node harden"}
	}
	return auditCheck{name, auditOK, "refusé, clés uniquement", ""}
}
