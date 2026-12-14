package cmd

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dev-toolings/pvecli/internal/output"
	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/service"
)

// newNodeFirewallCmd pilote les règles du firewall de l'hôte PVE lui-même.
// C'est le niveau qui laisse un poste précis joindre l'API (8006) sans
// l'ajouter à l'IPSet « management », qui ouvre aussi le SSH du nœud.
func newNodeFirewallCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "firewall",
		Short: "Règles du firewall de l'hôte (GET/POST/DELETE /nodes/{node}/firewall/rules)",
		Long: `Règles du firewall de l'hôte PVE lui-même, pas d'un invité.

Exemple : laisser une VM lire l'API du nœud, et rien d'autre.

  pvecli node firewall allow --dport 8006 --source 192.0.2.30 --comment "supervision"

PRIVILÈGE : « Sys.Modify » sur /nodes/{node}. Les règles datacenter, elles,
exigent « Sys.Modify » sur « / », que PVEAdmin ne porte pas.

PVE place une nouvelle règle EN TÊTE : toutes les positions suivantes se
décalent. Relis « ls » juste avant un « rm ».

Une règle de l'hôte ne filtre que si le firewall datacenter est actif ; tant
qu'il est éteint, rien n'est filtré et la règle reste inerte.`,
		Args: usage(cobra.NoArgs),
	}
	c.AddCommand(newNodeFwListCmd(), newNodeFwAllowCmd(), newNodeFwRmCmd())
	return c
}

// nodeFwTarget résout le client et le nœud, communs aux trois sous-commandes.
func nodeFwTarget(cmd *cobra.Command) (*pve.Client, string, error) {
	client, err := newClient(cmd)
	if err != nil {
		return nil, "", err
	}
	node, err := targetNode(cmd, nil)
	return client, node, err
}

// nodeFwRunner est le pipeline d'écriture habituel, à une nuance près : sans
// terminal, il n'exige pas --yes. Des scripts appellent déjà « allow » et « rm »
// ainsi, comme « lxc firewall ». Dans un terminal, la question est posée.
func nodeFwRunner(cmd *cobra.Command, client *pve.Client) *service.Runner {
	runner := newRunner(cmd, client)
	if !stdinIsTerminal() {
		runner.Gate = cliGate{cmd: cmd, yes: true}
	}
	return runner
}

// fwRuleExtras réunit les critères qui n'ont pas leur colonne.
func fwRuleExtras(r pve.FwRule) string {
	var parts []string
	for _, c := range [][2]string{{"macro", r.Macro}, {"dest", r.Dest}, {"sport", r.Sport}, {"iface", r.Iface}, {"icmp-type", r.ICMPType}} {
		if c[1] != "" {
			parts = append(parts, c[0]+"="+c[1])
		}
	}
	return strings.Join(parts, " ")
}

// fwRuleLine décrit une règle en entier, pour qu'on sache laquelle disparaît.
func fwRuleLine(r pve.FwRule) string {
	line := fmt.Sprintf("%s %s %s/%s depuis %s", r.Type, r.Action, orDash(r.Proto), orDash(r.Dport), orDash(r.Source))
	if extras := fwRuleExtras(r); extras != "" {
		line += " " + extras
	}
	if r.Comment != "" {
		line += " (" + r.Comment + ")"
	}
	return line
}

func newNodeFwListCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "ls",
		Short: "Liste les règles de l'hôte dans leur ordre d'application",
		Long: `Liste les règles de l'hôte dans leur ordre d'application.

AUTRES CRITÈRES porte ce qui restreint encore une règle : macro, destination,
port source, interface. Une règle sans protocole ni port, mais avec
« macro=SSH », n'accepte que SSH.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts, err := renderOptions(cmd)
			if err != nil {
				return err
			}
			client, node, err := nodeFwTarget(cmd)
			if err != nil {
				return err
			}
			rules, err := client.NodeFwRules(cmd.Context(), node)
			if err != nil {
				return err
			}
			if len(rules) == 0 && opts.Format == output.Table {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "aucune règle sur l'hôte %s\n", node)
				return nil
			}
			// Des scripts lisent ces colonnes par position : une nouvelle va à la
			// fin, jamais au milieu.
			rows := output.Rows{Headers: []string{"POS", "SENS", "ACTION", "ACTIVE", "PROTO", "PORT", "SOURCE", "COMMENTAIRE", "AUTRES CRITÈRES"}}
			for _, r := range rules {
				rows.Cells = append(rows.Cells, []string{
					strconv.Itoa(r.Pos), r.Type, r.Action, yesNo(r.Enable != 0),
					orDash(r.Proto), orDash(r.Dport), orDash(r.Source), r.Comment, orDash(fwRuleExtras(r)),
				})
			}
			return output.Render(cmd.OutOrStdout(), opts, rules, rows)
		},
	}
	addRenderFlags(c)
	return c
}

func newNodeFwAllowCmd() *cobra.Command {
	var proto, dport, source, comment string
	c := &cobra.Command{
		Use:   "allow",
		Short: "Ajoute une règle ACCEPT entrante sur l'hôte",
		Long: `Ajoute une règle ACCEPT en entrée sur l'hôte.

  pvecli node firewall allow --dport 8006 --source 192.0.2.30

--source est requis : une règle sans source ouvrirait le port à tous.
Il accepte une IP, un CIDR, ou « +nom » pour un IPSet (voir « pvecli fw ipset »).`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dport == "" || source == "" {
				return &exitError{code: pve.ExitUsage, msg: "--dport et --source sont requis"}
			}
			// PVE accepterait « icmp » avec un port, et poserait une règle qui
			// n'ouvre pas ce qu'on croit.
			if proto != "tcp" && proto != "udp" {
				return &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("--proto %q : attendu tcp ou udp", proto)}
			}
			client, node, err := nodeFwTarget(cmd)
			if err != nil {
				return err
			}
			if comment == "" {
				comment = "pvecli node firewall allow"
			}
			v := url.Values{}
			v.Set("type", "in")
			v.Set("action", "ACCEPT")
			v.Set("enable", "1")
			v.Set("proto", proto)
			v.Set("dport", dport)
			v.Set("source", source)
			v.Set("comment", comment)

			before := 0
			_, err = nodeFwRunner(cmd, client).Run(cmd.Context(), service.Mutation{
				Target: node,
				Plan: service.Plan{
					Node: node, Method: "POST", Path: "/nodes/" + node + "/firewall/rules", Payload: v,
					Effect:   fmt.Sprintf("%s/%s de l'hôte accepté depuis %s, en tête des règles", proto, dport, source),
					Rollback: "pvecli node firewall ls, puis rm <pos>",
					Verify:   "relecture des règles de l'hôte",
				},
				PreRead: func(ctx context.Context) (service.State, error) {
					rules, err := client.NodeFwRules(ctx, node)
					before = len(rules)
					return service.State{Exists: true}, err
				},
				Write: func(ctx context.Context) (string, error) { return "", client.AddNodeFwRule(ctx, node, v) },
				PostRead: func(ctx context.Context) (service.State, error) {
					rules, err := client.NodeFwRules(ctx, node)
					if err == nil && len(rules) <= before {
						err = fmt.Errorf("la règle n'apparaît pas dans la relecture de l'hôte %s", node)
					}
					return service.State{Exists: true}, err
				},
			})
			if dryRun, _ := cmd.Flags().GetBool("dry-run"); err != nil || dryRun {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "règle ajoutée sur l'hôte %s : ACCEPT %s/%s depuis %s\n", node, proto, dport, source)
			// Un jeton limité au nœud ne peut pas lire cette option : il n'y a
			// alors rien à affirmer.
			if on, err := client.ClusterFirewallEnabled(cmd.Context()); err == nil && !on {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "⚠ le firewall DATACENTER est inactif : cette règle ne filtre rien tant qu'il n'est pas activé.")
			}
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&proto, "proto", "tcp", "protocole : tcp ou udp")
	f.StringVar(&dport, "dport", "", "port de destination (requis)")
	f.StringVar(&source, "source", "", "IP, CIDR, ou +ipset autorisé (requis)")
	f.StringVar(&comment, "comment", "", "commentaire de la règle")
	addWriteFlags(c)
	return c
}

func newNodeFwRmCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "rm <pos>",
		Short: "Supprime la règle de l'hôte à la position donnée",
		Long: `Supprime la règle de l'hôte à la position donnée par « ls ».

Une position n'est pas un identifiant : tout ajout la décale. La commande montre
donc la règle visée, et PVE refuse si les règles changent avant la suppression.
--dry-run la montre sans rien supprimer.

Retirer la règle qui t'ouvre l'API peut te couper l'accès au nœud.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			pos, err := strconv.Atoi(args[0])
			if err != nil || pos < 0 {
				return &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("position invalide : %q", args[0])}
			}
			client, node, err := nodeFwTarget(cmd)
			if err != nil {
				return err
			}
			rules, err := client.NodeFwRules(cmd.Context(), node)
			if err != nil {
				return err
			}
			var target *pve.FwRule
			for i := range rules {
				if rules[i].Pos == pos {
					target = &rules[i]
				}
			}
			if target == nil {
				return fmt.Errorf("aucune règle en position %d sur l'hôte %s (voir « pvecli node firewall ls »)", pos, node)
			}

			_, err = nodeFwRunner(cmd, client).Run(cmd.Context(), service.Mutation{
				Target:      strconv.Itoa(pos),
				Destructive: true,
				Plan: service.Plan{
					Node: node, Method: "DELETE", Path: fmt.Sprintf("/nodes/%s/firewall/rules/%d", node, pos),
					Effect:   "suppression de la règle : " + fwRuleLine(*target),
					Rollback: "recréer la règle à la main",
					Verify:   "relecture des règles de l'hôte",
				},
				PreRead: func(context.Context) (service.State, error) { return service.State{Exists: true}, nil },
				Write: func(ctx context.Context) (string, error) {
					return "", client.DeleteNodeFwRule(ctx, node, pos, target.Digest)
				},
				PostRead: func(ctx context.Context) (service.State, error) {
					after, err := client.NodeFwRules(ctx, node)
					if err == nil && len(after) >= len(rules) {
						err = fmt.Errorf("l'hôte %s a toujours %d règles après la suppression", node, len(after))
					}
					return service.State{}, err
				},
			})
			if dryRun, _ := cmd.Flags().GetBool("dry-run"); err != nil || dryRun {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "règle %d supprimée de l'hôte %s : %s\n", pos, node, fwRuleLine(*target))
			return nil
		},
	}
	addWriteFlags(c)
	return c
}
