package cmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dev-toolings/pvecli/internal/output"
	"github.com/dev-toolings/pvecli/internal/pve"
	"github.com/spf13/cobra"
)

// agentReadTimeout bounds one memory read: a hung agent must not hold a listing
// for the whole HTTP budget.
const agentReadTimeout = 5 * time.Second

// agentReadSlots matches the three pvedaemon workers that serve these calls.
// More requests would only queue on the node, and burn their timeout there.
const agentReadSlots = 3

func newVMCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "vm",
		Short: "Inspecte les machines virtuelles QEMU",
		Args:  usage(cobra.NoArgs),
	}
	c.AddCommand(newGuestListCmd(pve.TypeQEMU), newGuestShowCmd(pve.TypeQEMU))
	c.AddCommand(statusCommands(pve.TypeQEMU)...)
	c.AddCommand(newVMCreateCmd(), newGuestRemoveCmd(pve.TypeQEMU), newVMSetCmd(), newVMResizeCmd())
	c.AddCommand(newVMCloneCmd(), newVMTemplateCmd())
	c.AddCommand(newSnapshotCmd(pve.TypeQEMU), newVMAgentCmd(), newVMIPCmd(), newVMMemCmd())
	c.AddCommand(newMigrateCmd(pve.TypeQEMU))
	c.AddCommand(newGuestFirewallCmd(pve.TypeQEMU))
	c.AddCommand(newVMDeclareCmd())
	return c
}

func newLXCCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "lxc",
		Short: "Inspecte les conteneurs LXC",
		Args:  usage(cobra.NoArgs),
	}
	c.AddCommand(newGuestListCmd(pve.TypeLXC), newGuestShowCmd(pve.TypeLXC))
	c.AddCommand(statusCommands(pve.TypeLXC)...)
	c.AddCommand(newSnapshotCmd(pve.TypeLXC))
	c.AddCommand(newLXCCreateCmd(), newGuestRemoveCmd(pve.TypeLXC), newLXCSetCmd(), newLXCCloneCmd())
	c.AddCommand(newMigrateCmd(pve.TypeLXC))
	c.AddCommand(newLXCExecCmd())
	c.AddCommand(newGuestFirewallCmd(pve.TypeLXC))
	c.AddCommand(newLXCDeclareCmd())
	return c
}

func newGuestCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "guest",
		Short: "Vue unifiée des VM et des conteneurs",
		Args:  usage(cobra.NoArgs),
	}
	c.AddCommand(newGuestListCmd(""))
	return c
}

// newGuestListCmd serves `vm ls`, `lxc ls` and `guest ls`: the three differ
// only by which families they fetch.
func newGuestListCmd(kind pve.GuestType) *cobra.Command {
	var (
		tag string
		all bool
	)

	label := map[pve.GuestType]string{
		pve.TypeQEMU: "les machines virtuelles QEMU (GET /nodes/{node}/qemu)",
		pve.TypeLXC:  "les conteneurs LXC (GET /nodes/{node}/lxc)",
		"":           "les VM et les conteneurs, fusionnés",
	}[kind]

	c := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "Liste " + label,
		Long: `Liste ` + label + `.

Un template est une VM portant un drapeau, pas un objet d'un autre type : la
colonne TEMPLATE existe pour qu'il ne soit jamais confondu avec une VM éteinte.
C'est cette nature qui rend le clonage possible (PVX-024).

La colonne RAM ne compte pas le cache disque. Pour une VM, le chiffre vient de
/proc/meminfo lu par l'agent invité, car celui de PVE inclut le cache. Si
l'agent ne répond pas, la cellule garde le chiffre de PVE et le signale par
« cache inclus ». Un conteneur LXC n'a pas ce problème : PVE retire déjà le
cache. En JSON, « mem » reste le chiffre de PVE et « memreal » porte la mesure.`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts, err := renderOptions(cmd)
			if err != nil {
				return err
			}
			client, err := newClient(cmd)
			if err != nil {
				return err
			}

			nodes, err := targetNodes(cmd, client, all)
			if err != nil {
				return err
			}

			// Initialised, not nil: an empty listing must serialise as [] so
			// that `pvecli vm ls -o json | jq '.[].name'` works on a lab with
			// no VMs. A nil slice encodes to null, and jq stops there.
			guests := []pve.Guest{}
			for _, node := range nodes {
				var found []pve.Guest
				if kind == pve.TypeQEMU || kind == "" {
					vms, err := client.VMs(cmd.Context(), node)
					if err != nil {
						return err
					}
					found = append(found, vms...)
				}
				if kind == pve.TypeLXC || kind == "" {
					cts, err := client.Containers(cmd.Context(), node)
					if err != nil {
						return err
					}
					found = append(found, cts...)
				}

				// Filtering client-side rather than through the API:
				// /nodes/{n}/qemu takes no tag parameter, and this is the shape
				// the `managed` guard of M6 will reuse. It comes before the
				// agent reads so a discarded VM costs no round trip.
				if tag != "" {
					kept := found[:0]
					for _, g := range found {
						if g.HasTag(tag) {
							kept = append(kept, g)
						}
					}
					found = kept
				}

				readGuestMemory(cmd.Context(), client, node, found)
				guests = append(guests, found...)
			}

			return output.Render(cmd.OutOrStdout(), opts, guests, guestRows(guests, kind == ""))
		},
	}

	c.Flags().StringVar(&tag, "tag", "", "ne garde que les guests portant ce tag")
	c.Flags().BoolVar(&all, "all", false, "interroge tous les nœuds, pas seulement celui par défaut")
	addRenderFlags(c)
	return c
}

// targetNodes resolves which nodes to query.
func targetNodes(cmd *cobra.Command, client *pve.Client, all bool) ([]string, error) {
	if !all {
		node, err := targetNode(cmd, nil)
		if err != nil {
			return nil, err
		}
		return []string{node}, nil
	}
	nodes, err := client.Nodes(cmd.Context())
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.Node)
	}
	return names, nil
}

func guestRows(guests []pve.Guest, withType bool) output.Rows {
	rows := output.Rows{Headers: []string{"VMID", "NOM", "STATUT"}}
	if withType {
		rows.Headers = append(rows.Headers, "TYPE")
	}
	rows.Headers = append(rows.Headers, "CPU", "RAM", "DISQUE", "UPTIME", "TEMPLATE", "TAGS")

	for _, g := range guests {
		cells := []string{strconv.Itoa(g.VMID), g.Name, g.Status}
		if withType {
			cells = append(cells, string(g.Type))
		}
		cells = append(cells,
			fmt.Sprintf("%s (%d)", output.Ratio(g.CPU), g.CPUs),
			guestRAMCell(g),
			output.Bytes(g.MaxDisk),
			output.Uptime(g.Uptime),
			yesNo(g.IsTemplate()),
			strings.Join(g.TagList(), ","),
		)
		rows.Cells = append(rows.Cells, cells)
	}
	return rows
}

// readGuestMemory fills MemReal on every running VM. The reads run in parallel
// because each one is a round trip through the agent, and the index carries no
// such figure: this is the N+1 that the listing accepts to stop showing the
// page cache as used memory. A read takes its slot before its timer starts, so
// its budget is not spent waiting behind the other reads of this command.
func readGuestMemory(ctx context.Context, client *pve.Client, node string, guests []pve.Guest) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, agentReadSlots)
	for i := range guests {
		if guests[i].Type != pve.TypeQEMU || guests[i].Status != "running" {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			guests[i].MemReal = guestMemUsed(ctx, client, node, guests[i].VMID)
		})
	}
	wg.Wait()
}

// guestMemUsed answers 0 on any agent failure rather than an error: a VM with
// no agent, or a token without VM.GuestAgent.FileRead, must not break a listing.
// The caller then shows the PVE figure and says that it includes the cache.
func guestMemUsed(ctx context.Context, client *pve.Client, node string, vmid int) int64 {
	ctx, cancel := context.WithTimeout(ctx, agentReadTimeout)
	defer cancel()
	info, err := client.AgentMeminfo(ctx, node, vmid)
	if err != nil {
		return 0
	}
	return info.Used()
}

// guestRAMCell shows the memory without the page cache. An LXC figure already
// excludes it, since PVE subtracts `file` from the cgroup usage.
func guestRAMCell(g pve.Guest) string {
	if g.MemReal > 0 {
		return fmt.Sprintf("%s / %s", output.Bytes(g.MemReal), output.Bytes(g.MaxMem))
	}
	cell := fmt.Sprintf("%s / %s", output.Bytes(g.Mem), output.Bytes(g.MaxMem))
	if g.Type == pve.TypeQEMU && g.Status == "running" {
		return cell + " (cache inclus)"
	}
	return cell
}

func yesNo(b bool) string {
	if b {
		return "oui"
	}
	return "—"
}

func newGuestShowCmd(kind pve.GuestType) *cobra.Command {
	var raw bool

	c := &cobra.Command{
		Use:   "show <vmid>",
		Short: "Décrit un guest : configuration et état courant",
		Long: `Combine la configuration et l'état courant en une seule vue.

Les clés « à options » de PVE (« virtio0: local-lvm:vm-100-disk-0,size=20G »)
sont parsées en structures plutôt qu'affichées brutes : les afficher telles
quelles reviendrait à montrer à l'opérateur la même énigme que l'API nous a
montrée.

--raw affiche la réponse API sans interprétation.`,
		Args: usage(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			vmid, err := strconv.Atoi(args[0])
			if err != nil {
				return &exitError{code: pve.ExitUsage, msg: fmt.Sprintf("vmid invalide : %q", args[0])}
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

			cfg, err := client.GuestConfig(cmd.Context(), node, kind, vmid)
			if err != nil {
				return err
			}
			st, err := client.GuestStatus(cmd.Context(), node, kind, vmid)
			if err != nil {
				return err
			}

			if raw {
				return output.Render(cmd.OutOrStdout(), opts,
					map[string]any{"config": cfg, "status": st}, output.Rows{})
			}
			if kind == pve.TypeQEMU && st.Status == "running" {
				st.MemReal = guestMemUsed(cmd.Context(), client, node, vmid)
			}
			return output.Render(cmd.OutOrStdout(), opts,
				map[string]any{"config": cfg, "status": st}, guestDetailRows(kind, cfg, st))
		},
	}

	c.Flags().BoolVar(&raw, "raw", false, "affiche la réponse API telle quelle")
	addRenderFlags(c)
	return c
}

// guestMemoryCell spells out what the bare ratio hides.
//
// PVE derives `mem` from virtio-balloon as total_mem minus free_mem, so the
// guest's page cache counts as used. A Docker host at rest therefore reads as
// 6.0 / 6.0 GiB, which looks like an incident and is not one. The cell leads
// with what the agent says the guest really uses, keeps the PVE figure so the
// line still reconciles with the console, and falls back on it when the agent
// does not answer. The suffix adds what the guest itself calls free,
// what the node really hands out (high for the same reason, since a touched
// page is an allocated page), and the memory PSI, the only counter that says
// whether the guest is actually starved.
//
// The suffix fields come from status/current. LXC reports none of them, and
// each one is therefore optional.
func guestMemoryCell(kind pve.GuestType, st *pve.GuestStatus) string {
	cell := fmt.Sprintf("%s / %s", output.Bytes(st.Mem), output.Bytes(st.MaxMem))

	var detail []string
	if st.MemReal > 0 {
		cell = fmt.Sprintf("%s / %s", output.Bytes(st.MemReal), output.Bytes(st.MaxMem))
		detail = append(detail, "Proxmox "+output.Bytes(st.Mem))
	} else if kind == pve.TypeQEMU && st.Status == "running" {
		detail = append(detail, "cache inclus")
	}
	if st.FreeMem > 0 {
		detail = append(detail, "libre invité "+output.Bytes(st.FreeMem))
	}
	if st.MemHost > 0 {
		detail = append(detail, "hôte "+output.Bytes(st.MemHost))
	}
	if b := balloonDetail(st); b != "" {
		detail = append(detail, b)
	}
	if p := st.PressureMemorySome; p != nil {
		line := "pression " + output.Percent(p.Float())
		// `full` means every task stalled at once, not merely some of them. It
		// is the reading that precedes the OOM killer, so it earns its own
		// mention on the rare occasions it leaves zero.
		if f := st.PressureMemoryFull; f != nil && f.Float() > 0 {
			line += " (bloqué " + output.Percent(f.Float()) + ")"
		}
		detail = append(detail, line)
	}

	if len(detail) == 0 {
		return cell
	}
	return cell + "  (" + strings.Join(detail, " · ") + ")"
}

// balloonDetail names the RAM the balloon actually leaves the guest when it
// is below the configured size. Without it the line reads "x / 5.0 GiB" while
// the guest only has 2.5 GiB: the console's figure is the ceiling, not what
// the kernel inside sees. "plancher" means the host can take nothing more,
// and that this guest is the one absorbing the node's pressure.
func balloonDetail(st *pve.GuestStatus) string {
	if !st.Squeezed() {
		return ""
	}
	line := "ballon " + output.Bytes(st.BalloonInfo.Actual) + " sur " + output.Bytes(st.BalloonInfo.MaxMem)
	if st.AtBalloonFloor() {
		line += ", plancher atteint"
	}
	return line
}

func guestDetailRows(kind pve.GuestType, cfg pve.GuestConfig, st *pve.GuestStatus) output.Rows {
	rows := output.Rows{Headers: []string{"CHAMP", "VALEUR"}}
	add := func(k, v string) {
		if v != "" {
			rows.Cells = append(rows.Cells, []string{k, v})
		}
	}

	add("vmid", strconv.Itoa(st.VMID))
	add("nom", firstNonEmpty(st.Name, cfg.String("name"), cfg.String("hostname")))
	add("statut", st.Status)
	if st.QMPStatus != "" && st.QMPStatus != st.Status {
		add("qmpstatus", st.QMPStatus)
	}
	add("verrou", st.Lock)
	add("uptime", output.Uptime(st.Uptime))
	add("cpu", fmt.Sprintf("%d vcpu", st.CPUs))
	add("mémoire", guestMemoryCell(kind, st))
	add("tags", strings.ReplaceAll(firstNonEmpty(st.Tags, cfg.String("tags")), ";", ", "))
	add("os", cfg.String("ostype"))

	for _, key := range append(cfg.KeysWithPrefix("scsi"), append(cfg.KeysWithPrefix("virtio"),
		append(cfg.KeysWithPrefix("sata"), append(cfg.KeysWithPrefix("ide"), cfg.KeysWithPrefix("rootfs")...)...)...)...) {
		opt := pve.ParseOptionString(cfg.String(key))
		detail := opt.Value
		if size := opt.Get("size"); size != "" {
			detail += "  taille=" + size
		}
		add("disque "+key, detail)
	}

	for _, key := range cfg.KeysWithPrefix("net") {
		opt := pve.ParseOptionString(cfg.String(key))
		model, mac := "", opt.Value
		for _, k := range opt.Keys() {
			if k == "virtio" || k == "e1000" || k == "rtl8139" || k == "vmxnet3" {
				model, mac = k, opt.Get(k)
			}
		}
		// A container interface carries neither: its model is always veth, and
		// it names itself with `name=` — reading it like a VM interface prints
		// an empty column instead of the two facts that are there.
		if model == "" && mac == "" {
			model, mac = opt.Get("name"), opt.Get("hwaddr")
		}
		detail := strings.TrimSpace(fmt.Sprintf("%s %s", model, mac))
		if br := opt.Get("bridge"); br != "" {
			detail += "  pont=" + br
		}
		if ip := opt.Get("ip"); ip != "" {
			detail += "  ip=" + ip
		}
		add("réseau "+key, detail)
	}

	// cloud-init lives in ordinary config keys; surfacing it separately is
	// what makes PVX-027 legible.
	//
	// A container has no cloud-init at all: `nameserver` and `searchdomain` are
	// plain LXC keys applied at creation. Labelling them "cloud-init" would
	// send an operator looking for a drive that is not there.
	prefix := "cloud-init "
	if kind == pve.TypeLXC {
		prefix = ""
	}
	for _, key := range []string{"ciuser", "ipconfig0", "nameserver", "searchdomain", "sshkeys"} {
		if v := cfg.String(key); v != "" {
			if key == "sshkeys" {
				v = "(présentes)"
			}
			add(prefix+key, v)
		}
	}

	return rows
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
