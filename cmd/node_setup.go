package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/dev-toolings/pvecli/internal/aptcheck"
	"github.com/dev-toolings/pvecli/internal/nag"
	"github.com/dev-toolings/pvecli/internal/nodeupgrade"
	"github.com/dev-toolings/pvecli/internal/output"
	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/service"
	"github.com/spf13/cobra"
)

type nodeSetupReport struct {
	Node        string             `json:"node"`
	Version     string             `json:"version"`
	Applied     bool               `json:"applied"`
	Complete    bool               `json:"complete"`
	Rebooted    bool               `json:"rebooted"`
	RepoChanges aptcheck.NoSubPlan `json:"repo_changes"`
	Storages    []pve.Storage      `json:"storages"`
	Updates     *aptcheck.Report   `json:"updates,omitempty"`
}

func newNodeSetupCmd() *cobra.Command {
	var noSubscription, upgrade, reboot, setupSSH bool
	var user, fingerprint string
	c := &cobra.Command{
		Use:   "setup [node]",
		Short: "Prépare un nœud Proxmox après son installation",
		Long: `Prépare un Proxmox déjà installé depuis un seul point d'entrée.
Sans accès API existant, utilise l'URL HTTPS, confirme le certificat, demande le
mot de passe administrateur et conserve le jeton dans un fichier chiffré par
systemd-creds. Le nœud est détecté s'il est seul. Les stockages et les mises à
jour sont ensuite vérifiés.

Les dépôts actuels sont conservés par défaut. Passe --no-subscription pour
activer les dépôts publics et désactiver enterprise. --upgrade installe les
paquets disponibles via SSH. --setup-ssh propose une clé dédiée à ce poste,
l'autorise sur le nœud et la teste avant l'installation des paquets. Ajoute
--reboot pour redémarrer si le nouveau noyau le demande.

--dry-run affiche l'aperçu sans créer de configuration ni de jeton. Fournis
--fingerprint (SHA-256 vérifié) pour automatiser un premier accès HTTPS.`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if reboot && !upgrade {
				return &exitError{code: pve.ExitUsage, msg: "--reboot exige --upgrade"}
			}
			return runNodeSetup(cmd, args, user, fingerprint, noSubscription, upgrade, reboot, setupSSH)
		},
	}
	c.Flags().BoolVar(&noSubscription, "no-subscription", false, "configure les dépôts publics sur un nœud sans abonnement")
	c.Flags().BoolVar(&upgrade, "upgrade", false, "installe aussi les mises à jour via SSH par clé")
	c.Flags().BoolVar(&setupSSH, "setup-ssh", false, "génère, autorise et teste une clé SSH dédiée (terminal)")
	c.Flags().BoolVar(&reboot, "reboot", false, "avec --upgrade, redémarre le nœud si un nouveau noyau est installé")
	c.Flags().StringVar(&user, "user", "root@pam", "compte administrateur pour le premier accès API")
	c.Flags().StringVar(&fingerprint, "fingerprint", "", "empreinte SHA-256 du certificat vérifiée sur le nœud")
	c.Flags().String("ssh-host", "", "hôte SSH pour --upgrade (défaut : hôte de l'endpoint)")
	c.Flags().String("ssh-user", "root", "utilisateur SSH pour --upgrade")
	addWriteFlags(c)
	addRenderFlags(c)
	return c
}

func runNodeSetup(cmd *cobra.Command, args []string, user, fingerprint string, noSubscription, upgrade, reboot, setupSSH bool) error {
	opts, err := renderOptions(cmd)
	if err != nil {
		return err
	}
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	if !dryRun {
		lock, err := lockNodeSetup(cmd)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
	}
	client, eff, dir, err := nodeSetupAccess(cmd, args, user, fingerprint, dryRun, reboot)
	if err != nil {
		return err
	}
	node := eff.Node
	if client == nil {
		steps := "vérifier le certificat HTTPS, créer le jeton et le conserver chiffré, inspecter les stockages et rafraîchir l'index APT"
		if noSubscription {
			steps += ", avec bascule vers les dépôts sans abonnement"
		}
		if setupSSH {
			steps += ", générer, autoriser et vérifier une clé SSH dédiée"
		}
		if upgrade {
			steps += ", puis installer les mises à jour disponibles via SSH"
		}
		if reboot {
			steps += " et redémarrer si le noyau le demande"
		}
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Aperçu de la première configuration :", steps)
		return output.Render(cmd.OutOrStdout(), opts, nodeSetupReport{Node: node}, output.Rows{
			Headers: []string{"CHAMP", "VALEUR"},
			Cells:   [][]string{{"nœud", node}, {"statut", "aperçu, accès API à créer"}},
		})
	}
	ctx := cmd.Context()
	status, err := client.NodeStatus(ctx, node)
	if err != nil {
		return err
	}
	repos, err := client.AptRepositories(ctx, node)
	if err != nil {
		return err
	}
	if len(repos.Errors) != 0 {
		return fmt.Errorf("%d fichier(s) de dépôts APT illisible(s) sur %s. Détails : pvecli node repo ls %s", len(repos.Errors), node, node)
	}
	storages, err := client.Storages(ctx, node)
	if err != nil {
		return err
	}
	report := nodeSetupReport{Node: node, Version: status.PVEVersion, Storages: storages}
	if noSubscription {
		report.RepoChanges = aptcheck.PlanNoSubscription(repos)
	}
	var ssh nag.SSH
	if setupSSH || upgrade {
		ssh, err = nagSSH(cmd)
		if err != nil {
			return err
		}
	}
	marker := filepath.Join(dir, "complete-"+setupDigest(node, eff.TokenID, eff.TLS.Fingerprint, fmt.Sprint(noSubscription, upgrade, reboot)))
	if setupSSH {
		marker += "-" + setupDigest(ssh.Host, ssh.User)[:20]
	}
	_, markerErr := os.Stat(marker)
	configured := markerErr == nil && report.RepoChanges.Empty()
	if configured && (!setupSSH ||
		(!dryRun && ssh.Identity != "" && verifySetupSSH(cmd, ssh, node) == nil)) {
		report.Complete = true
		return renderNodeSetup(cmd, opts, report)
	} else if markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) {
		return markerErr
	}
	plan := service.Plan{
		Node:    node,
		Method:  "POST",
		Path:    "/nodes/" + node + "/apt/update",
		Payload: url.Values{"quiet": {"1"}},
		Effect:  "rafraîchir l'index APT",
		Verify:  "attendre la tâche APT et relire les mises à jour disponibles",
	}
	if !report.RepoChanges.Empty() {
		repoPlan := noSubServicePlan(node, report.RepoChanges)
		plan.Effect = fmt.Sprintf("avant le rafraîchissement, %s %s\n           %s",
			repoPlan.Method, repoPlan.Path, repoPlan.Effect)
		plan.Rollback = repoPlan.Rollback
	}
	if upgrade {
		plan.Effect += "\n           installer les paquets disponibles via SSH"
	}
	if setupSSH {
		plan.Effect += "\n           autoriser et tester la clé SSH du poste sur " + ssh.Target()
	}
	if reboot {
		plan.Effect += "\n           redémarrer le nœud si le noyau le demande (interrompt ses invités)"
	}
	if configured {
		plan = service.Plan{Node: node, Method: "SSH", Path: ssh.Target(),
			Effect: "vérifier et rétablir l'accès de la clé dédiée"}
	}

	result, err := newRunner(cmd, client).Run(ctx, service.Mutation{
		Target: node,
		Plan:   plan,
		PreRead: func(context.Context) (service.State, error) {
			return service.State{Exists: true, Raw: report}, nil
		},
		Write: func(ctx context.Context) (string, error) {
			if setupSSH {
				var err error
				ssh, err = prepareSetupSSH(cmd, ssh, node)
				if err != nil {
					return "", err
				}
			}
			if configured {
				return "", nil
			}
			if markerErr == nil {
				if err := os.Remove(marker); err != nil {
					return "", err
				}
			}
			if !report.RepoChanges.Empty() {
				if err := applyNoSub(ctx, client, node, repos, report.RepoChanges); err != nil {
					return "", fmt.Errorf("bascule des dépôts interrompue, des changements peuvent déjà être appliqués. Relis avec pvecli node repo ls %s : %w", node, err)
				}
				current, err := client.AptRepositories(ctx, node)
				if err != nil {
					return "", fmt.Errorf("dépôts modifiés, relecture impossible sur %s : %w", node, err)
				}
				if len(current.Errors) != 0 || !aptcheck.PlanNoSubscription(current).Empty() {
					return "", fmt.Errorf("la relecture des dépôts sur %s ne confirme pas la configuration sans abonnement", node)
				}
			}
			if err := syncAptIndex(cmd, client, node); err != nil {
				if !report.RepoChanges.Empty() {
					return "", fmt.Errorf("dépôts configurés, rafraîchissement APT interrompu. Relance la configuration pour reprendre : %w", err)
				}
				return "", err
			}
			if !upgrade {
				return "", nil
			}
			updates, err := assessNode(ctx, client, node)
			if err != nil {
				return "", err
			}
			if updates.Partial {
				return "", fmt.Errorf("la liste des mises à jour est partielle")
			}
			if updates.UpdatesAvailable() {
				script := setupSSHNodeGuard(node) + nodeupgrade.Script()
				if err := ssh.Run(ctx, script, cmd.ErrOrStderr(), cmd.ErrOrStderr()); err != nil {
					return "", err
				}
				if reboot {
					updates, err = assessNode(ctx, client, node)
					if err != nil {
						return "", fmt.Errorf("paquets installés, état du noyau illisible : %w", err)
					}
				}
			}
			if reboot && updates.RebootRequired() {
				boot, err := loadBoot(ctx, client, node)
				if err != nil {
					return "", fmt.Errorf("liste des invités illisible avant redémarrage : %w", err)
				}
				writeBootPreview(cmd, boot)
				if _, err := rebootAndWait(ctx, cmd, client, node, 10*time.Minute); err != nil {
					return "", err
				}
				report.Rebooted = true
			}
			return "", nil
		},
		PostRead: func(ctx context.Context) (service.State, error) {
			if configured {
				report.Complete = true
				return service.State{Exists: true, Raw: report}, nil
			}
			updates, err := assessNode(ctx, client, node)
			if err != nil {
				return service.State{}, fmt.Errorf("index APT rafraîchi, lecture des mises à jour impossible sur %s : %w", node, err)
			}
			if upgrade {
				if updates.Partial || updates.UpdatesAvailable() {
					return service.State{}, fmt.Errorf("la relecture APT ne confirme pas que tous les paquets ont été mis à jour sur %s", node)
				}
				if reboot && updates.RebootRequired() {
					return service.State{}, fmt.Errorf("le nœud %s utilise encore l'ancien noyau", node)
				}
				status, err := client.NodeStatus(ctx, node)
				if err != nil {
					return service.State{}, err
				}
				report.Version = status.PVEVersion
			}
			report.Applied, report.Updates = true, &updates
			return service.State{Exists: true, Raw: report}, nil
		},
	})
	if err != nil {
		return err
	}
	report = result.Raw.(nodeSetupReport)
	if report.Applied {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			return fmt.Errorf("configuration appliquée, enregistrement de sa fin impossible : %w", err)
		}
		report.Complete = true
	}
	return renderNodeSetup(cmd, opts, report)
}

func renderNodeSetup(cmd *cobra.Command, opts output.Options, report nodeSetupReport) error {
	rows := output.Rows{Headers: []string{"CHAMP", "VALEUR"}, Cells: [][]string{
		{"nœud", report.Node},
		{"version", report.Version},
	}}
	if report.Applied {
		verdict := report.Updates.Verdict()
		if report.Updates.Partial {
			verdict += " (rapport partiel)"
		}
		rows.Cells = append(rows.Cells, []string{"APT", verdict})
		if report.Rebooted {
			rows.Cells = append(rows.Cells, []string{"redémarrage", "retour du nœud vérifié"})
		}
	} else if report.Complete {
		rows.Cells = append(rows.Cells, []string{"APT", "configuration déjà terminée"})
	} else {
		rows.Cells = append(rows.Cells, []string{"APT", "aperçu, index à rafraîchir"})
	}
	for _, storage := range report.Storages {
		rows.Cells = append(rows.Cells, []string{storage.Storage, fmt.Sprintf("%s, actif : %s, %s libres sur %s (%s)",
			storage.Type, yesNo(storage.Active == 1), output.Bytes(storage.Avail), output.Bytes(storage.Total), storage.Content)})
	}
	return output.Render(cmd.OutOrStdout(), opts, report, rows)
}
