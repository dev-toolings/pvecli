package cmd

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/service"
)

// newGuestFirewallCmd regroupe le pilotage du firewall PVE d'un guest. C'est
// la best practice Proxmox : filtrer à l'hyperviseur, par-guest, via l'API —
// pas du nftables posé à la main dans l'invité.
func newGuestFirewallCmd(kind pve.GuestType) *cobra.Command {
	group := cliGroup(kind)
	c := &cobra.Command{
		Use:   "firewall",
		Short: "Pilote le firewall PVE " + fwOf(kind),
		Long: fmt.Sprintf(`Pilote le firewall PVE %s : le filtrage vit à l'hyperviseur.

Rappel de best practice : une règle de guest ne filtre QUE si (1) le firewall
datacenter est actif, et (2) l'interface porte « firewall=1 ». « %s firewall
enable » pose le second ; le premier est une bascule globale, que
« pvecli node harden » active avec un retour arrière automatique.`, fwOf(kind), group),
		Args: usage(cobra.NoArgs),
	}
	c.AddCommand(newFwShowCmd(kind))
	for _, w := range []*cobra.Command{newFwEnableCmd(kind), newFwDisableCmd(kind), newFwAllowCmd(kind), newFwRuleRmCmd(kind)} {
		if kind == pve.TypeQEMU {
			addWriteFlags(w)
		}
		c.AddCommand(w)
	}
	return c
}

// fwOf nomme le guest dans l'aide.
func fwOf(kind pve.GuestType) string {
	if kind == pve.TypeLXC {
		return "d'un conteneur"
	}
	return "d'une VM"
}

// fwRunner est le pipeline d'écriture. Côté « lxc », les commandes existaient
// avant --dry-run et --yes, et des scripts les appellent : elles gardent leur
// comportement, sans question ni plan affiché.
func fwRunner(cmd *cobra.Command, client *pve.Client, kind pve.GuestType) *service.Runner {
	runner := newRunner(cmd, client)
	if kind == pve.TypeLXC {
		runner.Gate = cliGate{cmd: cmd, yes: true}
		runner.Progress = io.Discard
	}
	return runner
}

func newFwShowCmd(kind pve.GuestType) *cobra.Command {
	return &cobra.Command{
		Use:   "show <vmid>",
		Short: "Affiche l'état du firewall du guest",
		Args:  usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			vmid, node, client, err := fwTarget(cmd, args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			dc, err := client.ClusterFirewallEnabled(ctx)
			if err != nil {
				return err
			}
			opts, err := client.GuestFwOptions(ctx, node, kind, vmid)
			if err != nil {
				return err
			}
			rules, err := client.GuestFwRules(ctx, node, kind, vmid)
			if err != nil {
				return err
			}

			_, _ = fmt.Fprintf(out, "firewall datacenter : %s\n", onOff(dc))
			if !dc {
				_, _ = fmt.Fprintln(out, "  ⚠ tant qu'il est inactif, AUCUNE règle ci-dessous ne filtre.")
			}
			_, _ = fmt.Fprintf(out, "firewall du guest   : %s (policy_in=%s policy_out=%s)\n",
				onOff(opts.Enable != 0), orDash(opts.PolicyIn), orDash(opts.PolicyOut))
			if kind == pve.TypeQEMU {
				cfg, err := client.GuestConfig(ctx, node, kind, vmid)
				if err != nil {
					return err
				}
				if open := pve.UnfilteredNICs(cfg); len(open) != 0 {
					_, _ = fmt.Fprintf(out, "  ⚠ interfaces sans firewall=1, donc non filtrées : %s\n", strings.Join(open, ", "))
				}
			}
			if len(rules) == 0 {
				_, _ = fmt.Fprintln(out, "règles              : (aucune)")
				return nil
			}
			_, _ = fmt.Fprintln(out, "règles :")
			for _, r := range rules {
				_, _ = fmt.Fprintf(out, "  [%d] %s %s proto=%s dport=%s source=%s %s\n",
					r.Pos, r.Type, r.Action, orDash(r.Proto), orDash(r.Dport), orDash(r.Source), r.Comment)
			}
			return nil
		},
	}
}

func newFwEnableCmd(kind pve.GuestType) *cobra.Command {
	var policyIn string
	nics, extra := "net0", ""
	if kind == pve.TypeQEMU {
		nics = "chaque interface"
		extra = "\n  - laisse passer le DHCP (dhcp=1), sans quoi une VM en DHCP perd son adresse ;"
	}
	c := &cobra.Command{
		Use:   "enable <vmid>",
		Short: "Active le firewall du guest : NIC firewall=1 + politique par défaut",
		Long: fmt.Sprintf(`Active le firewall du guest selon la best practice deny-in :
  - pose « firewall=1 » sur %s (sans quoi rien ne filtre) ;%s
  - met le firewall du guest à enable=1, policy_in=DROP (par défaut), policy_out=ACCEPT.

Les connexions entrantes sans règle sont alors coupées, SSH compris. Ouvre
d'abord ce qu'il faut avec « %s firewall allow ». Si le firewall datacenter est
inactif, la commande le signale : il faudra l'activer (« pvecli node harden »)
pour que tout ceci prenne effet.`, nics, extra, cliGroup(kind)),
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch policyIn {
			case "DROP", "REJECT", "ACCEPT":
			default:
				return &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("--policy-in %q : attendu DROP, REJECT ou ACCEPT", policyIn)}
			}
			vmid, node, client, err := fwTarget(cmd, args)
			if err != nil {
				return err
			}
			owner, err := newOwnership(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			v := url.Values{}
			v.Set("enable", "1")
			v.Set("policy_in", policyIn)
			v.Set("policy_out", "ACCEPT")
			if kind == pve.TypeQEMU {
				v.Set("dhcp", "1")
			}

			// La configuration est lue avant le plan, pour nommer les cartes.
			cfg, err := client.GuestConfig(ctx, node, kind, vmid)
			if err != nil {
				return err
			}
			change, err := pve.NICFirewallChange(kind, cfg, true)
			if err != nil {
				return fmt.Errorf("guest %d : %w", vmid, err)
			}
			changed := slices.Sorted(maps.Keys(change))
			effect := "entrées refusées par défaut (policy_in=" + policyIn + ")"
			if len(changed) != 0 {
				effect += ", puis firewall=1 sur " + strings.Join(changed, ", ")
			}

			_, err = fwRunner(cmd, client, kind).Run(ctx, service.Mutation{
				Target: strconv.Itoa(vmid),
				Plan: service.Plan{
					Node: node, Method: "PUT", Path: fmt.Sprintf("/nodes/%s/%s/%d/firewall/options", node, kind, vmid), Payload: v,
					Effect:   effect,
					Rollback: fmt.Sprintf("pvecli %s firewall disable %d", cliGroup(kind), vmid),
					Verify:   "relecture des options et des interfaces du guest",
				},
				PreRead: func(context.Context) (service.State, error) {
					// Seule la carte réseau est déclarée par Terraform. « lxc »
					// n'a jamais eu cette garde : ses scripts continuent.
					if kind == pve.TypeQEMU && len(change) != 0 {
						if err := owner.check(vmid, cfg.String("tags"), opNICFirewall); err != nil {
							return service.State{}, err
						}
					}
					return service.State{Exists: true, Lock: cfg.String("lock")}, nil
				},
				Write: func(ctx context.Context) (string, error) {
					if err := client.SetGuestFwOptions(ctx, node, kind, vmid, v); err != nil {
						return "", err
					}
					if len(change) == 0 {
						return "", nil
					}
					return client.UpdateGuestConfig(ctx, node, kind, vmid, change)
				},
				PostRead: func(ctx context.Context) (service.State, error) {
					opts, err := client.GuestFwOptions(ctx, node, kind, vmid)
					if err != nil {
						return service.State{}, err
					}
					cfg, err := client.GuestConfig(ctx, node, kind, vmid)
					if err != nil {
						return service.State{}, err
					}
					left, err := pve.NICFirewallChange(kind, cfg, true)
					if err == nil && (opts.Enable == 0 || len(left) != 0) {
						err = fmt.Errorf("la relecture du guest %d ne montre pas le firewall actif", vmid)
					}
					return service.State{Exists: true}, err
				},
			})
			if dryRun, _ := cmd.Flags().GetBool("dry-run"); err != nil || dryRun {
				return err
			}

			for _, nic := range changed {
				_, _ = fmt.Fprintf(out, "%s : firewall=1 posé\n", nic)
			}
			_, _ = fmt.Fprintf(out, "firewall du guest %d : actif, policy_in=%s\n", vmid, policyIn)

			dc, err := client.ClusterFirewallEnabled(ctx)
			if err == nil && !dc {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(),
					"⚠ le firewall DATACENTER est inactif : rien ne filtre tant qu'il n'est pas activé.\n"+
						"  « pvecli node harden » l'active, avec un retour arrière si l'accès se perd.")
			}
			return nil
		},
	}
	if kind == pve.TypeQEMU {
		addOwnershipFlag(c)
		c.Long += "\n" + ownershipHelp
	}
	c.Flags().StringVar(&policyIn, "policy-in", "DROP", "politique par défaut en entrée : DROP, REJECT ou ACCEPT")
	return c
}

func newFwDisableCmd(kind pve.GuestType) *cobra.Command {
	return &cobra.Command{
		Use:   "disable <vmid>",
		Short: "Désactive le firewall du guest (les règles restent, inertes)",
		Args:  usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			vmid, node, client, err := fwTarget(cmd, args)
			if err != nil {
				return err
			}
			v := url.Values{}
			v.Set("enable", "0")
			read := func(ctx context.Context) (service.State, *pve.FwOptions, error) {
				opts, err := client.GuestFwOptions(ctx, node, kind, vmid)
				return service.State{Exists: true}, opts, err
			}
			_, err = fwRunner(cmd, client, kind).Run(cmd.Context(), service.Mutation{
				Target: strconv.Itoa(vmid),
				Plan: service.Plan{
					Node: node, Method: "PUT", Path: fmt.Sprintf("/nodes/%s/%s/%d/firewall/options", node, kind, vmid), Payload: v,
					Effect:   "plus aucun filtrage de ce guest, les règles restent",
					Rollback: fmt.Sprintf("pvecli %s firewall enable %d", cliGroup(kind), vmid),
					Verify:   "relecture des options du guest",
				},
				PreRead: func(ctx context.Context) (service.State, error) {
					st, _, err := read(ctx)
					return st, err
				},
				Write: func(ctx context.Context) (string, error) {
					return "", client.SetGuestFwOptions(ctx, node, kind, vmid, v)
				},
				PostRead: func(ctx context.Context) (service.State, error) {
					st, opts, err := read(ctx)
					if err == nil && opts.Enable != 0 {
						err = fmt.Errorf("la relecture du guest %d montre un firewall toujours actif", vmid)
					}
					return st, err
				},
			})
			if dryRun, _ := cmd.Flags().GetBool("dry-run"); err != nil || dryRun {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "firewall du guest %d : désactivé\n", vmid)
			return nil
		},
	}
}

func newFwAllowCmd(kind pve.GuestType) *cobra.Command {
	var proto, dport, source, comment string
	group := cliGroup(kind)
	c := &cobra.Command{
		Use:   "allow <vmid>",
		Short: "Ajoute une règle ACCEPT entrante",
		Long: fmt.Sprintf(`Ajoute une règle ACCEPT en entrée.

  pvecli %[1]s firewall allow 221 --dport 5432 --source 192.168.1.220
  pvecli %[1]s firewall allow 221 --dport 7700 --source +dc/infra_clients

--source accepte une IP, un CIDR, ou « +nom » pour un IPSet (voir « pvecli fw ipset »).
Sans --source, le port est ouvert à tous.`, group),
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if dport == "" {
				return &exitError{code: pve.ExitUsage, msg: "--dport est requis"}
			}
			vmid, node, client, err := fwTarget(cmd, args)
			if err != nil {
				return err
			}
			v := url.Values{}
			v.Set("type", "in")
			v.Set("action", "ACCEPT")
			v.Set("enable", "1")
			v.Set("proto", proto)
			v.Set("dport", dport)
			from := "tous"
			if source != "" {
				v.Set("source", source)
				from = source
			}
			if comment == "" {
				comment = "pvecli " + group + " firewall allow"
			}
			v.Set("comment", comment)

			before := 0
			_, err = fwRunner(cmd, client, kind).Run(cmd.Context(), service.Mutation{
				Target: strconv.Itoa(vmid),
				Plan: service.Plan{
					Node: node, Method: "POST", Path: fmt.Sprintf("/nodes/%s/%s/%d/firewall/rules", node, kind, vmid), Payload: v,
					Effect:   fmt.Sprintf("%s/%s accepté depuis %s, en tête des règles", proto, dport, from),
					Rollback: fmt.Sprintf("pvecli %s firewall show %d, puis rm %d <pos>", group, vmid, vmid),
					Verify:   "relecture des règles du guest",
				},
				PreRead: func(ctx context.Context) (service.State, error) {
					rules, err := client.GuestFwRules(ctx, node, kind, vmid)
					before = len(rules)
					return service.State{Exists: true}, err
				},
				Write: func(ctx context.Context) (string, error) {
					return "", client.AddGuestFwRule(ctx, node, kind, vmid, v)
				},
				PostRead: func(ctx context.Context) (service.State, error) {
					rules, err := client.GuestFwRules(ctx, node, kind, vmid)
					if err == nil && len(rules) <= before {
						err = fmt.Errorf("la règle n'apparaît pas dans la relecture du guest %d", vmid)
					}
					return service.State{Exists: true}, err
				},
			})
			if dryRun, _ := cmd.Flags().GetBool("dry-run"); err != nil || dryRun {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "règle ajoutée : ACCEPT %s/%s depuis %s\n", proto, dport, orDash(source))
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&proto, "proto", "tcp", "protocole : tcp ou udp")
	f.StringVar(&dport, "dport", "", "port de destination (requis)")
	f.StringVar(&source, "source", "", "IP, CIDR, ou +ipset autorisé")
	f.StringVar(&comment, "comment", "", "commentaire de la règle")
	return c
}

func newFwRuleRmCmd(kind pve.GuestType) *cobra.Command {
	return &cobra.Command{
		Use:   "rm <vmid> <pos>",
		Short: "Supprime la règle à la position donnée",
		Args:  usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			pos, err := strconv.Atoi(args[1])
			if err != nil {
				return &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("position invalide : %q", args[1])}
			}
			vmid, node, client, err := fwTarget(cmd, args)
			if err != nil {
				return err
			}
			rules, err := client.GuestFwRules(cmd.Context(), node, kind, vmid)
			if err != nil {
				return err
			}
			at := slices.IndexFunc(rules, func(r pve.FwRule) bool { return r.Pos == pos })
			if at < 0 {
				return fmt.Errorf("aucune règle en position %d sur le guest %d (voir « pvecli %s firewall show %d »)", pos, vmid, cliGroup(kind), vmid)
			}
			_, err = fwRunner(cmd, client, kind).Run(cmd.Context(), service.Mutation{
				Target:      strconv.Itoa(vmid),
				Destructive: true,
				Plan: service.Plan{
					Node: node, Method: "DELETE", Path: fmt.Sprintf("/nodes/%s/%s/%d/firewall/rules/%d", node, kind, vmid, pos),
					Effect:   "suppression de la règle : " + fwRuleLine(rules[at]),
					Rollback: "recréer la règle à la main",
					Verify:   "relecture des règles du guest",
				},
				PreRead: func(context.Context) (service.State, error) { return service.State{Exists: true}, nil },
				Write: func(ctx context.Context) (string, error) {
					return "", client.DeleteGuestFwRule(ctx, node, kind, vmid, pos, rules[at].Digest)
				},
				PostRead: func(ctx context.Context) (service.State, error) {
					after, err := client.GuestFwRules(ctx, node, kind, vmid)
					if err == nil && len(after) >= len(rules) {
						err = fmt.Errorf("la règle %d est toujours dans la relecture du guest %d", pos, vmid)
					}
					return service.State{Exists: true}, err
				},
			})
			if dryRun, _ := cmd.Flags().GetBool("dry-run"); err != nil || dryRun {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "règle %d supprimée\n", pos)
			return nil
		},
	}
}

// newFwCmd est le pilotage des IPSets datacenter — des ensembles d'IP
// réutilisables qu'une règle référence par « +nom ».
func newFwCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "fw",
		Short: "Firewall datacenter : IPSets réutilisables",
		Args:  usage(cobra.NoArgs),
	}
	c.AddCommand(newIPSetCmd())
	return c
}

func newIPSetCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ipset",
		Short: "Ensembles d'IP réutilisables (niveau datacenter)",
		Args:  usage(cobra.NoArgs),
	}

	c.AddCommand(&cobra.Command{
		Use:   "ls",
		Short: "Liste les IPSets",
		Args:  usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			sets, err := client.IPSets(cmd.Context())
			if err != nil {
				return err
			}
			for _, s := range sets {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-20s %s\n", s.Name, s.Comment)
			}
			return nil
		},
	})

	c.AddCommand(&cobra.Command{
		Use:   "create <name> [comment]",
		Short: "Crée un IPSet",
		Args:  usage(cobra.RangeArgs(1, 2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			comment := ""
			if len(args) == 2 {
				comment = args[1]
			}
			if err := client.CreateIPSet(cmd.Context(), args[0], comment); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "ipset %q créé\n", args[0])
			return nil
		},
	})

	c.AddCommand(&cobra.Command{
		Use:   "show <name>",
		Short: "Liste les entrées d'un IPSet",
		Args:  usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			entries, err := client.IPSetEntries(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			for _, e := range entries {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%-20s %s\n", e.CIDR, e.Comment)
			}
			return nil
		},
	})

	c.AddCommand(&cobra.Command{
		Use:   "add <name> <cidr> [comment]",
		Short: "Ajoute une IP/CIDR à un IPSet",
		Args:  usage(cobra.RangeArgs(2, 3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			comment := ""
			if len(args) == 3 {
				comment = args[2]
			}
			if err := client.AddIPSetEntry(cmd.Context(), args[0], args[1], comment); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s ajouté à %q\n", args[1], args[0])
			return nil
		},
	})

	c.AddCommand(&cobra.Command{
		Use:   "del <name> <cidr>",
		Short: "Retire une IP/CIDR d'un IPSet",
		Args:  usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			if err := client.DelIPSetEntry(cmd.Context(), args[0], args[1]); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s retiré de %q\n", args[1], args[0])
			return nil
		},
	})

	return c
}

// fwTarget résout vmid + nœud + client, communs à toutes les sous-commandes.
func fwTarget(cmd *cobra.Command, args []string) (int, string, *pve.Client, error) {
	vmid, err := strconv.Atoi(args[0])
	if err != nil {
		return 0, "", nil, &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("vmid invalide : %q", args[0])}
	}
	client, err := newClient(cmd)
	if err != nil {
		return 0, "", nil, err
	}
	node, err := targetNode(cmd, nil)
	if err != nil {
		return 0, "", nil, err
	}
	return vmid, node, client, nil
}

func onOff(b bool) string {
	if b {
		return "actif"
	}
	return "inactif"
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
