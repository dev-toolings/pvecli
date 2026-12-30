package cmd

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dev-toolings/pvecli/internal/output"
	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/dev-toolings/pvecli/internal/service"
	"github.com/spf13/cobra"
)

// diskSize is the pattern of the PVE schema, whose unit is optional there. It
// is mandatory here: without one PVE reads bytes, and "40" typed for 40 GiB
// would come back as a puzzling refusal to shrink.
var diskSize = regexp.MustCompile(`^\+?\d+(\.\d+)?[KMGT]$`)

var diskBuses = []string{"scsi", "virtio", "sata", "ide"}

func newVMResizeCmd() *cobra.Command {
	var disk string

	c := &cobra.Command{
		Use:   "resize <vmid> <taille>",
		Short: "Agrandit un disque d'une VM (PUT /nodes/{node}/qemu/{vmid}/resize)",
		Long: `Agrandit un disque d'une VM, allumée ou éteinte.

La taille porte son unité (K, M, G ou T). « 40G » fixe la taille finale,
« +10G » ajoute à la taille actuelle. Sans --disk, le disque de démarrage est
choisi. Proxmox ne sait pas rétrécir un disque : l'opération est irréversible.

Le disque grandit, pas le système de fichiers de l'invité. Une image cloud-init
étend sa partition racine au prochain démarrage ; sinon, dans la VM :
growpart puis resize2fs (ext4) ou xfs_growfs (xfs).
` + ownershipHelp + `

Endpoint : PUT /api2/json/nodes/{node}/qemu/{vmid}/resize`,
		Example: "  pvecli vm resize 210 40G\n  pvecli vm resize 210 +10G --disk scsi1",
		Args:    usage(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			vmid, err := strconv.Atoi(args[0])
			if err != nil {
				return &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("vmid invalide : %q", args[0])}
			}
			size := strings.ToUpper(args[1])
			if !diskSize.MatchString(size) {
				return &exitError{code: pve.ExitUsage,
					msg: fmt.Sprintf("taille invalide : %q — attendu 40G (finale) ou +10G (ajout)", args[1])}
			}
			opts, err := renderOptions(cmd)
			if err != nil {
				return err
			}
			client, err := newClient(cmd)
			if err != nil {
				return err
			}
			node, err := targetNode(cmd, nil)
			if err != nil {
				return err
			}
			owner, err := newOwnership(cmd)
			if err != nil {
				return err
			}

			cfg, err := client.GuestConfig(cmd.Context(), node, pve.TypeQEMU, vmid)
			if err != nil {
				return err
			}
			if disk == "" {
				disk = bootDisk(cfg)
			}
			before := volumeSize(cfg, disk)
			if before == "" {
				return &exitError{code: pve.ExitUsage,
					msg: fmt.Sprintf("disque %q introuvable sur la VM %d — disques : %s",
						disk, vmid, strings.Join(resizableDisks(cfg), ", "))}
			}

			o := pve.ResizeOptions{Disk: disk, Size: size}
			result, err := newRunner(cmd, client).Run(cmd.Context(), service.Mutation{
				Target: strconv.Itoa(vmid),
				Plan: service.Plan{
					Node:     node,
					Method:   "PUT",
					Path:     pve.ResizePath(node, vmid),
					Payload:  o.Values(),
					Effect:   fmt.Sprintf("disque %s de la VM %d : %s → %s", disk, vmid, before, size),
					Rollback: "aucun — un disque ne se rétrécit pas",
					Verify:   fmt.Sprintf("relecture de la taille de %s", disk),
				},
				PreRead: func(ctx context.Context) (service.State, error) {
					st, err := client.GuestStatus(ctx, node, pve.TypeQEMU, vmid)
					if err != nil {
						return service.State{}, err
					}
					if err := owner.check(vmid, st.Tags, opSetConfig); err != nil {
						return service.State{}, err
					}
					return guestState(st), nil
				},
				Write: func(ctx context.Context) (string, error) {
					return client.ResizeDisk(ctx, node, vmid, o)
				},
				PostRead: func(ctx context.Context) (service.State, error) {
					cfg, err := client.GuestConfig(ctx, node, pve.TypeQEMU, vmid)
					if err != nil {
						return service.State{}, err
					}
					return service.State{Exists: true, Status: volumeSize(cfg, disk), Raw: cfg}, nil
				},
			})
			if err != nil {
				return err
			}

			after := size
			if cfg, ok := result.Raw.(pve.GuestConfig); ok {
				after = volumeSize(cfg, disk)
			}
			return output.Render(cmd.OutOrStdout(), opts, result.Raw, output.Rows{
				Headers: []string{"DISQUE", "AVANT", "APRÈS"},
				Cells:   [][]string{{disk, before, after}},
			})
		},
	}

	c.Flags().StringVar(&disk, "disk", "", "disque à agrandir, ex. scsi0 (défaut : le disque de démarrage)")
	addOwnershipFlag(c)
	addWriteFlags(c)
	addRenderFlags(c)
	return c
}

// resizableDisks lists the disks of a VM, without its CD-ROM drives: the
// cloud-init volume carries a size too, and growing it means nothing.
func resizableDisks(cfg pve.GuestConfig) []string {
	var disks []string
	for _, bus := range diskBuses {
		for _, key := range cfg.KeysWithPrefix(bus) {
			if volumeSize(cfg, key) != "" {
				disks = append(disks, key)
			}
		}
	}
	return disks
}

// bootDisk returns the first disk of the boot order, or the only disk there is.
// With several disks and no boot order, guessing would grow the wrong one.
func bootDisk(cfg pve.GuestConfig) string {
	disks := resizableDisks(cfg)
	order, _ := strings.CutPrefix(cfg.String("boot"), "order=")
	for _, device := range strings.Split(order, ";") {
		for _, disk := range disks {
			if device == disk {
				return disk
			}
		}
	}
	if len(disks) == 1 {
		return disks[0]
	}
	return ""
}

// volumeSize reads "20G" out of "local-lvm:vm-210-disk-0,iothread=1,size=20G".
func volumeSize(cfg pve.GuestConfig, disk string) string {
	var size string
	for _, option := range strings.Split(cfg.String(disk), ",") {
		if option == "media=cdrom" {
			return ""
		}
		if value, ok := strings.CutPrefix(option, "size="); ok {
			size = value
		}
	}
	return size
}
